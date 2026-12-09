package deployment

import (
	"errors"
	"fmt"

	"gpuworks.ai/gpuworks/internal/server/countlimit"
	"gpuworks.ai/gpuworks/internal/server/nodelabel"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// CountLimits answers a write against its tenant's count limits
// (countlimit.Counter, ADR 0102 decision 3.1): whether the tenant has a
// limit at all, the limit a write's least estimate would exceed given what
// the tenant holds now, and the tenant's limit on deployments, which the
// store counts again in the transaction that inserts one.
type CountLimits interface {
	Limited(tenant uint) bool
	Check(tenant uint, a countlimit.Ask) *countlimit.Refusal
	DeploymentsCap(tenant uint) (countlimit.Limit, bool)
}

// limited reports whether tenant has a count limit in force; a write of a
// tenant without one is never judged, and reads nothing for it.
func (s *Service) limited(tenant store.TenantID) bool {
	return s.d.CountLimits != nil && s.d.CountLimits.Limited(uint(tenant))
}

// refuseCounts refuses a write asking a of tenant past one of its count
// limits: 409 LIMIT_EXCEEDED with the limit's figures and its owner's
// notice.
func (s *Service) refuseCounts(tenant store.TenantID, a countlimit.Ask) error {
	if !s.limited(tenant) {
		return nil
	}
	if r := s.d.CountLimits.Check(uint(tenant), a); r != nil {
		return conflict(r.ProductError())
	}
	return nil
}

// deploymentInserts is the tenant's store handle a deployment is inserted
// through, counting the tenant's deployments in the inserting transaction
// when it has a limit on them, and the mapping of what the insert returns:
// past the limit it is LIMIT_EXCEEDED, as the snapshot's check would have
// said had the two concurrent creates not both passed it.
func (s *Service) deploymentInserts(tenant store.TenantID) (*store.TenantStore, func(error) error) {
	handle := s.d.Store.InTenant(tenant)
	if !s.limited(tenant) {
		return handle, CreateRowError
	}
	limit, ok := s.d.CountLimits.DeploymentsCap(uint(tenant))
	if !ok {
		return handle, CreateRowError
	}
	return handle.WithDeploymentCap(limit.Max), func(err error) error {
		var capped *store.DeploymentCapError
		if errors.As(err, &capped) {
			return conflict(limit.Refusal(capped.Held, 1).ProductError())
		}
		return CreateRowError(err)
	}
}

// intentAsk is what replicas more replicas of dep ask, a deployment more
// when it is a new one (planning.IntentAsk), under reqs, its node
// requirements; dep's node is read only for a tenant with a limit.
func (s *Service) intentAsk(dep *store.Deployment, node *store.Node, reqs nodelabel.Requirements, replicas int, newDeployment bool) (countlimit.Ask, error) {
	if node == nil && dep.NodeID != 0 {
		n, err := s.d.Store.NodeByID(dep.NodeID)
		switch {
		case err == nil:
			node = n
		case !errors.Is(err, store.ErrNotFound):
			return countlimit.Ask{}, internal(fmt.Errorf("deployment %d node: %w", dep.ID, err))
		}
	}
	a := planning.IntentAsk(dep, node, reqs, replicas)
	if newDeployment {
		a.Deployments = 1
	}
	return a, nil
}

// CheckReplicaCounts refuses raising dep's replicas from from to to past a
// count limit of its tenant: the replicas added are asked at their least
// (planning.IntentAsk) against what the tenant's instances hold now. A
// write that does not raise them is never refused, nor one raising a
// stopped deployment's, which launches nothing until it is started
// (CheckStartCounts judges them then).
func (s *Service) CheckReplicaCounts(dep *store.Deployment, from, to int) error {
	if dep.State == store.DeployStopped {
		return nil
	}
	return s.checkReplicaCounts(dep, from, to)
}

func (s *Service) checkReplicaCounts(dep *store.Deployment, from, to int) error {
	if to <= from || !s.limited(dep.TenantID) {
		return nil
	}
	reqs, err := s.d.Store.DeploymentRequirements(dep.ID)
	if err != nil {
		return internal(fmt.Errorf("deployment %d requirements: %w", dep.ID, err))
	}
	a, err := s.intentAsk(dep, nil, reqs, to-max(from, 0), false)
	if err != nil {
		return err
	}
	return s.refuseCounts(dep.TenantID, a)
}

// CheckStartCounts refuses starting a stopped deployment past a count limit
// of its tenant: its replicas are asked at their least. Starting one that
// is not stopped asks nothing.
func (s *Service) CheckStartCounts(dep *store.Deployment) error {
	if dep.State != store.DeployStopped {
		return nil
	}
	return s.checkReplicaCounts(dep, 0, max(dep.Replicas, 1))
}

// CheckEditCounts refuses an edit of dep to next (under nextReqs, its
// edited node requirements) past a count limit of its tenant, as a start
// or a scale is refused: starting a stopped deployment asks all of next's
// replicas, raising a running one's asks the replicas added, each at its
// least under the edited configuration. An edit that only replaces the
// replicas in place, or one saved on a stopped deployment without a
// start, asks nothing here; each replacement waits at its launch when it
// passes a limit (ADR 0102 decision 3.2).
func (s *Service) CheckEditCounts(dep, next *store.Deployment, nextReqs nodelabel.Requirements, start bool) error {
	var replicas int
	switch {
	case dep.State == store.DeployStopped && start:
		replicas = max(next.Replicas, 1)
	case dep.State == store.DeployStopped:
		return nil
	default:
		replicas = max(next.Replicas, 1) - max(dep.Replicas, 1)
	}
	if replicas <= 0 || !s.limited(next.TenantID) {
		return nil
	}
	a, err := s.intentAsk(next, nil, nextReqs, replicas, false)
	if err != nil {
		return err
	}
	return s.refuseCounts(next.TenantID, a)
}
