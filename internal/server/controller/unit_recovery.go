package controller

import (
	"context"
	"encoding/json"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Recovering a replica in place is not new scheduling. A replica whose
// instance failed (a crash, a rank lost with its node past the reconnect
// grace) is recreated on the node it belongs to, and a unit a returning node
// took back from node replacement is started there again, whatever
// scheduling hold the node carries (store.Node.RecoversReplicas): a hold
// keeps what a node runs, and an instance that fails once must not shrink
// the deployment for as long as the hold lasts. The recovery uses no more
// cards than the replica had, its own when they are free.
//
// Everything else is new scheduling and is refused on a held node as before:
// a replica added by a scale-up, a new deployment, a unit moved or edited onto
// the node, and a pool replica that would land on the node from elsewhere. An
// operator's cordon or drain and the platform's cordon stop recovery too.

// replicaRecovery is a unit about to be recovered: the node its failed
// instance ran on and the cards it held, by index, zero and nil for a unit
// a returning node took back, whose failed instance is not known; and, by
// rank, the node (UUID) each rank ran on, or went back to, where known.
type replicaRecovery struct {
	node  uint
	gpus  []int
	ranks map[int]string
}

// rankNode is the node (UUID) on record for the rank, if any.
func (r *replicaRecovery) rankNode(rank int) (string, bool) {
	if r == nil {
		return "", false
	}
	uuid, ok := r.ranks[rank]
	return uuid, ok
}

// recoveryOf is the recovery the slot's launch makes, nil when it makes none:
// the newest failure of the slot's key it may still recover
// (planning.Recoverable: no launch replaced it yet, and the key's retry
// budget is not spent) that no other slot of the key recovers this pass, or
// a unit moved back to a node that returned (nodeFailover.returnedTo).
func (c *Controller) recoveryOf(deployment *unitDeployment, slot planning.UnitSlot, attempts []store.Instance) *replicaRecovery {
	if deployment.recoveries == nil {
		deployment.recoveries = map[string][]store.Instance{}
	}
	left, read := deployment.recoveries[slot.Key]
	if !read && len(attempts) > 0 {
		left = planning.Recoverable(slot.Key, attempts, deployment.insts, c.attemptCap())
	}
	if len(left) > 0 {
		deployment.recoveries[slot.Key] = left[1:]
		return failedGeneration(deployment, left[0])
	}
	deployment.recoveries[slot.Key] = left
	if slot.Unit.Pool() {
		return nil
	}
	if to := c.failover.returnedTo(deployment.dep, slot.Unit.Role, slot.Unit.Index); len(to) > 0 {
		return &replicaRecovery{ranks: to}
	}
	return nil
}

// failedGeneration is the recovery of a failed leader: its node and cards,
// and the node of each rank of its generation still on record, the
// leader's and its followers' (planning.GenerationRanks; a follower row is
// removed soon after its leader fails).
func failedGeneration(deployment *unitDeployment, leader store.Instance) *replicaRecovery {
	return &replicaRecovery{node: leader.NodeID, gpus: instanceGPUIndexes(leader), ranks: planning.GenerationRanks(leader, deployment.insts, deployment.nodeUUIDs)}
}

// takesUnit reports whether a unit's rank may start on node, one of the
// nodes the rank names (candidates): a node that takes replicas, or for a
// recovery a node only a scheduling holder holds that the recovery starts
// the rank on (planning.RecoveryRankNode): the node on record for the rank
// (replicaRecovery.ranks), or for a rank with none on record the one node
// the rank names, never one of several candidates. The server counts a
// recoverable failure on the same nodes (planning.RecoveryNodes), so a held
// node a recovery goes back to reads as working until then.
func takesUnit(node *store.Node, rec *replicaRecovery, rank int, candidates []string) bool {
	if node.Scheduling.TakesReplicas() {
		return true
	}
	if rec == nil || !node.RecoversReplicas() {
		return false
	}
	uuid, ok := planning.RecoveryRankNode(rec.ranks, rank, candidates)
	return ok && uuid == node.UUID
}

// recoverInPlace is the node a recovered pool replica starts on again: the
// node its failed instance ran on, when only a scheduling holder keeps it out
// of the candidate pool, it is online, still satisfies the deployment's node
// requirements and has room for the replica within the cards it had. A node
// that takes replicas is the pool's to rank as for any replica, and one that
// refuses leaves the replica to the pool, which places it elsewhere under the
// ordinary rules or says why it cannot.
func (c *Controller) recoverInPlace(ctx context.Context, deployment *unitDeployment, model *store.Model, rec *replicaRecovery) (*store.Node, bool) {
	if rec == nil || rec.node == 0 {
		return nil, false
	}
	dep := deployment.dep
	node, err := c.store.NodeByID(rec.node)
	if err != nil || node.Scheduling.TakesReplicas() || !node.RecoversReplicas() {
		return nil, false
	}
	if !c.hub.Online(node.UUID) || c.matchDeploymentRequirements(deployment, node) != nil {
		return nil, false
	}
	if refusal := c.hardDriverRefusal(deployment, node); refusal != nil {
		// The pool placement that follows says so when nothing else can
		// take the replica (pickPoolNode).
		deployment.driverFloor.recovery = refusal
		return nil, false
	}
	if refusal, err := c.modelUnavailable(dep, node, model, 0); refusal != nil || err != nil {
		return nil, false
	}
	req, templateLayer, _, err := c.launchRequest(dep, node, model, nil)
	if err != nil {
		return nil, false
	}
	topology, err := planning.RankTopology(node, nil, planning.GroupRank{Ranks: 1})
	if err != nil {
		return nil, false
	}
	req.Preview, req.Topology = true, topology
	plan, refusal, err := c.planRecovered(ctx, dep, node, req, templateLayer, rec, true)
	if err != nil || refusal != nil || !plan.Output.Fits() {
		c.log.Debug("replica not recovered on its held node", "dep", dep.ID, "node", node.UUID, "err", err)
		return nil, false
	}
	c.log.Info("replica recovered on its held node", "dep", dep.ID, "node", node.UUID)
	return node, true
}

// planRecovered plans a launch; on a node that takes no new replica, a
// recovery's launch is held to the cards its replica had: the same cards
// when they are free (pin, for the rank that held them), otherwise no more
// cards than it had, which the scheduler picks. A plan that needs more is
// new scheduling, refused as on any cordoned node.
//
// A unit node replacement moved back (rec.gpus nil: its last instance there
// is not known) is held to its cards another way. Each rank asks for the
// cards the deployment's row gives it (planning.DeploymentLaunch), and the
// recovery counts only while the unit would start as the undoing left it
// (returnedLaunch): no stop since, and no edit of what it starts with, its
// ranks' nodes and cards included. The unit is the one moved back, asking
// for the cards it asked for when it was moved away.
func (c *Controller) planRecovered(ctx context.Context, dep *store.Deployment, node *store.Node, req planning.LaunchRequest, templateLayer deploy.CatalogSelection, rec *replicaRecovery, pin bool) (planning.LaunchPlan, *scheduler.Reason, error) {
	if rec == nil || len(rec.gpus) == 0 || node.Scheduling.TakesReplicas() {
		return c.planInstanceLaunch(ctx, dep, node, req, templateLayer)
	}
	if pin && len(req.Placement.GPUIndexes) == 0 {
		own := req
		own.Placement.GPUIndexes = append([]int(nil), rec.gpus...)
		plan, refusal, err := c.planInstanceLaunch(ctx, dep, node, own, templateLayer)
		if err == nil && refusal == nil && plan.Output.Fits() {
			return plan, nil, nil
		}
	}
	plan, refusal, err := c.planInstanceLaunch(ctx, dep, node, req, templateLayer)
	if err == nil && refusal == nil && len(plan.Output.Result.Plan.GPUIndexes) > len(rec.gpus) {
		return plan, &scheduler.Reason{Code: scheduler.ReasonNodeCordoned, Params: map[string]any{"node": node.DisplayName()}}, nil
	}
	return plan, refusal, err
}

// instanceGPUIndexes are the device indexes an instance's cards had when it
// was last placed or probed; nil when its row records none.
func instanceGPUIndexes(inst store.Instance) []int {
	var out []int
	if json.Unmarshal([]byte(inst.GPUIndexes), &out) != nil {
		return nil
	}
	return out
}
