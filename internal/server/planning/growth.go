package planning

import (
	"slices"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// What grows a deployment, for a server that refuses growth (ADR 0131
// decision 3): a request that places a replica, a card or a unit the
// deployment did not have. The rules are pure; the API and the automation
// call them with what they read and refuse a growth with the limit's code.

// EditGrows reports whether an edit of dep to next, reaching the instances
// with apply and starting a stopped deployment when start is set, grows it:
// it retires instances and places them again (an apply other than none),
// starts the deployment, asks for more replicas, more cards per replica, or
// another node. Any other edit only writes configuration. A deployment
// whose cards per replica cannot be read is taken to grow.
func EditGrows(dep, next *store.Deployment, apply store.DeploymentEditApply, start bool) bool {
	if start || (apply != store.EditApplyNone && apply != "") {
		return true
	}
	if max(next.Replicas, 1) > max(dep.Replicas, 1) {
		return true
	}
	before, ok := replicaCards(dep)
	after, okNext := replicaCards(next)
	if !ok || !okNext || after > before {
		return true
	}
	return next.NodeID != dep.NodeID || !slices.Equal(unitNodes(next), unitNodes(dep))
}

// replicaCards is the fewest cards one replica of dep takes: TP×PP×DP when
// TP is stated (spread over its nodes for a multi-node deployment), the
// pipeline stages of every data-parallel copy when the scheduler sizes TP,
// or the cards an operator pinned when they are more.
func replicaCards(dep *store.Deployment) (int, bool) {
	placement, err := ParsePlacement(dep.Placement)
	if err != nil {
		return 0, false
	}
	spec, err := DeploymentParallelism(dep, placement)
	if err != nil {
		return 0, false
	}
	cards := spec.MinimumGPUs()
	if spec.Stated() {
		cards = spec.World() * spec.Normalized().DP
	}
	return max(cards, len(placement.GPUIndexes)), true
}

// unitNodes are the nodes a multi-node deployment's listed replicas name,
// in order; nil for one that lists none.
func unitNodes(dep *store.Deployment) []string {
	placement, err := ParsePlacement(dep.Placement)
	if err != nil {
		return nil
	}
	var out []string
	for _, unit := range placement.Units {
		for _, rank := range unit.Ranks() {
			out = append(out, rank.NodeUUID)
		}
	}
	return out
}

// PDUpdateGrows reports whether a PD update asking roles of a deployment
// placed as current grows it: a role with more units, or whose units take
// more cards in all, than it has.
func PDUpdateGrows(current *PDPlacement, roles map[string]PDRole) bool {
	for role, asked := range roles {
		units := current.Units(role)
		if len(asked.Units) > len(units) || pdRoleCards(current, role, asked.Units) > pdRoleCards(current, role, units) {
			return true
		}
	}
	return false
}

// pdRoleCards is the cards units of role take: each rank's share of the
// role's degrees, or the cards it pins when they are more.
func pdRoleCards(p *PDPlacement, role string, units []PDUnit) int {
	total := 0
	for _, unit := range units {
		share := p.RankGPUs(role, unit)
		for _, rank := range unit.Ranks() {
			total += max(share, len(rank.GPUIndexes))
		}
	}
	return total
}

// ScheduledReplicasGrow reports whether a schedule's replica order of
// replicas for role (empty for a deployment that is not PD) raises dep's
// count, as ScaleScheduled would set it: clamped to ReplicaBounds for a
// deployment that is not PD, as asked for a PD role.
func ScheduledReplicasGrow(dep *store.Deployment, role string, replicas int) bool {
	if pd, _ := PDOf(dep.Placement); pd != nil {
		return replicas > len(pd.Units(role))
	}
	lowest, highest := ReplicaBounds(dep, role)
	return min(max(replicas, lowest), highest) > max(dep.Replicas, 1)
}
