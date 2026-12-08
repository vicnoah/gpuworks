package planning

import (
	"slices"
	"sort"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// RecoverableAttempts are the failed attempts of a deployment the controller
// may still recover, as its next reconcile pass finds them: the deployment
// is active, its instances are matched to its units over the nodes it lists
// (MatchUnits, nodeUUIDs by id), the attempts its replicas no longer wait for
// are left behind (UnitMatch.KeptAttempts; the pass retires them), and each
// unit key keeps those Recoverable says, with the retry budget maxAttempts.
// Attempts of a unit the placement no longer has (UnitMatch.Stale) are
// retired too and are not in it. A deployment whose placement does not read
// is not reconciled and recovers nothing. It reads nothing.
//
// Whether the recovery then starts on the node the attempt failed on also
// depends on that node at the time (online, still meeting the deployment's
// requirements, room within the cards the replica had: the controller's
// recoverInPlace), so the attempts are those that may be recovered there.
// Only a unit's leader is an attempt; the nodes its other ranks go back to
// are RecoveryNodes.
func RecoverableAttempts(dep *store.Deployment, insts []store.Instance, nodeUUIDs map[uint]string, maxAttempts int) []store.Instance {
	var out []store.Instance
	for _, r := range recoverableAttempts(dep, insts, nodeUUIDs, maxAttempts) {
		out = append(out, r.attempt)
	}
	return out
}

// recoverableAttempt is a recoverable attempt and the unit it is the
// failure of.
type recoverableAttempt struct {
	unit    Unit
	attempt store.Instance
}

// recoverableAttempts is RecoverableAttempts with each attempt's unit.
func recoverableAttempts(dep *store.Deployment, insts []store.Instance, nodeUUIDs map[uint]string, maxAttempts int) []recoverableAttempt {
	if dep.State != store.DeployActive {
		return nil
	}
	pd, err := PDOf(dep.Placement)
	if err != nil {
		return nil
	}
	match := MatchUnits(UnitsOfDeployment(dep, pd, nodeUUIDs), insts, nodeUUIDs, dep.PlacementStrategy)
	match, _ = match.KeptAttempts(insts)
	// The units of a key are interchangeable: the same role and ranks.
	units := make(map[string]Unit, len(match.Slots))
	for _, slot := range match.Slots {
		units[slot.Key] = slot.Unit
	}
	keys := make([]string, 0, len(match.Failed))
	for key := range match.Failed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out []recoverableAttempt
	for _, key := range keys {
		for _, attempt := range Recoverable(key, match.Failed[key], insts, maxAttempts) {
			out = append(out, recoverableAttempt{unit: units[key], attempt: attempt})
		}
	}
	return out
}

// GenerationRanks are, by rank, the nodes (UUIDs, from nodeUUIDs by id) a
// failed leader's generation ran on that are still on record: the leader's,
// and each follower row of its generation's (SameGeneration). A follower row
// is removed soon after its leader fails, and a rank whose row is gone has
// no node on record. It is what the controller recovers the generation with.
func GenerationRanks(leader store.Instance, insts []store.Instance, nodeUUIDs map[uint]string) map[int]string {
	ranks := map[int]string{}
	if uuid := nodeUUIDs[leader.NodeID]; uuid != "" {
		ranks[0] = uuid
	}
	for _, inst := range insts {
		if inst.Headless && inst.NodeRank > 0 && SameGeneration(inst, leader) {
			if uuid := nodeUUIDs[inst.NodeID]; uuid != "" {
				ranks[inst.NodeRank] = uuid
			}
		}
	}
	return ranks
}

// RecoveryRankNode is the node (UUID) a recovery starts a unit's rank on
// whatever scheduling hold the node carries (store.Node.RecoversReplicas):
// the node on record for the rank (ranks, GenerationRanks), or for a rank
// with none on record the one node the rank names (candidates) when it names
// exactly one. ok is false for a rank with no node on record and several
// candidates, or none: a held node does not take it, and a node that takes
// replicas takes it as new scheduling would.
func RecoveryRankNode(ranks map[int]string, rank int, candidates []string) (string, bool) {
	if uuid, ok := ranks[rank]; ok {
		return uuid, true
	}
	if len(candidates) == 1 {
		return candidates[0], true
	}
	return "", false
}

// RecoveryNodes are the nodes (ids) the recovery of the failed leader of
// unit starts a rank on whatever scheduling hold they carry, each once: the
// node the leader failed on, and each rank's RecoveryRankNode over the
// leader's GenerationRanks, of the nodes nodeUUIDs has. A multi-node
// replica's recovery goes back to its follower nodes too, after its followers
// were withdrawn with the failed generation. It reads nothing.
func RecoveryNodes(unit Unit, leader store.Instance, insts []store.Instance, nodeUUIDs map[uint]string) []uint {
	return recoveryNodes(unit, leader, insts, nodeUUIDs, nodeIDs(nodeUUIDs))
}

// nodeIDs is nodeUUIDs the other way: the ids by UUID.
func nodeIDs(nodeUUIDs map[uint]string) map[string]uint {
	ids := make(map[string]uint, len(nodeUUIDs))
	for id, uuid := range nodeUUIDs {
		ids[uuid] = id
	}
	return ids
}

// recoveryNodes is RecoveryNodes with nodeUUIDs the other way (nodeIDs), for
// a caller that counts several attempts over the same nodes.
func recoveryNodes(unit Unit, leader store.Instance, insts []store.Instance, nodeUUIDs map[uint]string, ids map[string]uint) []uint {
	var out []uint
	add := func(id uint) {
		if id != 0 && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	add(leader.NodeID)
	if len(unit.Ranks) < 2 {
		return out
	}
	ranks := GenerationRanks(leader, insts, nodeUUIDs)
	for index, rank := range unit.Ranks {
		if uuid, ok := RecoveryRankNode(ranks, index, rank.Nodes); ok {
			add(ids[uuid])
		}
	}
	return out
}

// RecoverableByNode counts, by node, the failed attempts of rows'
// deployments the controller may still recover (RecoverableAttempts) on
// each node their recovery starts a rank on (RecoveryNodes): the node an
// attempt failed on, and a multi-node replica's other nodes, which hold no
// instance of it between the failure and the recovery.
// store.NodeWork.RecoverableInstances. It is the store.RecoveryRule.Count
// the server reads the work of the fleet with. It reads nothing.
func RecoverableByNode(rows store.RecoveryRows, maxAttempts int) map[uint]int {
	byDeployment := make(map[uint][]store.Instance, len(rows.Deployments))
	for _, inst := range rows.Instances {
		byDeployment[inst.DeploymentID] = append(byDeployment[inst.DeploymentID], inst)
	}
	out := map[uint]int{}
	for i := range rows.Deployments {
		dep := &rows.Deployments[i]
		// The nodes this deployment lists, as the controller reads them.
		listed := map[uint]string{}
		for _, id := range dep.NodeIDList() {
			if uuid := rows.NodeUUIDs[id]; uuid != "" {
				listed[id] = uuid
			}
		}
		insts := byDeployment[dep.ID]
		attempts := recoverableAttempts(dep, insts, listed, maxAttempts)
		if len(attempts) == 0 {
			continue
		}
		ids := nodeIDs(listed)
		for _, r := range attempts {
			for _, node := range recoveryNodes(r.unit, r.attempt, insts, listed, ids) {
				out[node]++
			}
		}
	}
	return out
}
