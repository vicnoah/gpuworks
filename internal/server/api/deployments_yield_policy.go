package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/server/yieldpolicy"
)

// setYieldPolicy sets how the deployment shares its GPUs with others and the
// parameters that go with it (docs/explanation/service-levels.md). A policy
// other than never needs a deployment planning.YieldPolicyRefusal allows: one
// that can sleep, single-node and not PD. It answers the
// policy as stored, naming the other idle-policy deployments on the same
// cards when the policy is idle: the two may share, but neither gives way
// to the other while busy.
func (a *apiHandlers) setYieldPolicy(w http.ResponseWriter, r *http.Request) {
	tenant := a.inTenant(r)
	dep, err := tenant.Deployment(parseUint(chi.URLParam(r, "id")))
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	var req dto.YieldPolicyRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	p, v := req.Parse()
	if v != nil {
		writeErr(w, http.StatusBadRequest, deployment.YieldPolicyViolation(v))
		return
	}
	if err := deployment.YieldPolicyRefusal(p, planning.YieldPolicyRefusal(dep), dep.Engine); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := a.d.Store.SetDeploymentYieldPolicy(dep.ID, p); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	out := dto.YieldPolicyOf(p)
	if p.Yield == yieldpolicy.Idle {
		if out.IdleNeighbours, err = a.idleNeighbours(tenant, dep); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// idleNeighbours names the other idle-policy deployments of dep's tenant
// with an instance on one of dep's cards. Cards are shared across tenants
// (ADR 0099 decision 6), but another tenant's deployment is never named to
// this one: its name is that tenant's (ADR 0099 decision 3). The
// neighbours' instances are read in one statement, in dep's tenant.
func (a *apiHandlers) idleNeighbours(tenant *store.TenantStore, dep *store.Deployment) ([]string, error) {
	mine, err := tenant.InstancesForDeployment(dep.ID)
	if err != nil {
		return nil, err
	}
	cards := planning.InstanceCards(mine)
	if len(cards) == 0 {
		return nil, nil
	}
	sharing, err := a.d.Store.SharingDeployments()
	if err != nil {
		return nil, err
	}
	names := map[uint]string{}
	var ids []uint
	for i := range sharing {
		other := &sharing[i]
		if other.ID == dep.ID || other.TenantID != dep.TenantID || !yieldpolicy.IdleNeighbours(yieldpolicy.Idle, other.YieldPolicy) {
			continue
		}
		names[other.ID] = other.Name
		ids = append(ids, other.ID)
	}
	insts, err := a.d.Store.InTenant(dep.TenantID).InstancesForDeployments(ids)
	if err != nil {
		return nil, err
	}
	byDeployment := map[uint][]store.Instance{}
	for _, in := range insts {
		byDeployment[in.DeploymentID] = append(byDeployment[in.DeploymentID], in)
	}
	var out []string
	for _, id := range ids {
		for card := range planning.InstanceCards(byDeployment[id]) {
			if cards[card] {
				out = append(out, names[id])
				break
			}
		}
	}
	return out, nil
}

// yieldPolicyDictionary answers the yield policies with their defaults,
// which parameters apply and the parameters' ranges, for a client's editor.
func (a *apiHandlers) yieldPolicyDictionary(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, dto.YieldPolicyDictionaryOf())
}
