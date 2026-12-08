package controller

import (
	"sort"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A multi-node group stuck in its collective init ends on the leader's
// start timeout, while the line that says why is often on another rank,
// and the other ranks are removed with the generation. So when a
// generation fails during startup the failure carries the other ranks'
// last output lines (ADR 0057, 2026-12-02 revision). They are read only
// where the generation ends, never on a status report: one bounded read of
// at most proto.MaxFailureEvidence lines per other rank, in rank order,
// until proto.MaxFailurePeers ranks have printed something. A rank that
// printed nothing does not count toward that limit, so a group of silent
// ranks costs up to nnodes-1 reads, once per failed generation.

// generationPeers are the other ranks' last lines for the failure with
// which checkGeneration ends a generation, rank by rank. A failure while
// serving, or one no process printed (a rank gone, a node offline, which
// has no phase), reads nothing.
func (c *Controller) generationPeers(deployment *unitDeployment, slot planning.UnitSlot, ranks []*store.Instance, failed int, failure proto.RuntimeFailure) []proto.PeerOutput {
	if c.views.output == nil || !planning.FailedStarting(failure) {
		return nil
	}
	var peers []proto.PeerOutput
	for index, inst := range ranks {
		if len(peers) == proto.MaxFailurePeers {
			break
		}
		if index == failed || inst == nil {
			continue
		}
		lines := c.views.output.LastOutput(inst.UUID, proto.MaxFailureEvidence)
		if len(lines) == 0 {
			continue
		}
		peer := proto.PeerOutput{Rank: index, Evidence: lines}
		if node := deployment.nodes[slot.Unit.Ranks[index].Nodes[0]]; node != nil {
			peer.Node = node.DisplayName()
		}
		peers = append(peers, peer)
	}
	return peers
}

// recordOrphanOutput is the same for a leader that failed by itself (its
// start timeout, an exit): MatchUnits gives its followers back as orphans,
// to be retired. Before they go, their last lines are put on the leader's
// failure (store.AddFailurePeers writes a failure that has none yet, so a
// later pass reads nothing again).
func (c *Controller) recordOrphanOutput(deployment *unitDeployment, insts []store.Instance, orphans []store.Instance) {
	if c.views.output == nil || len(orphans) == 0 {
		return
	}
	for _, leader := range insts {
		if leader.Headless || leader.NNodes <= 1 || leader.State != proto.InstFailed {
			continue
		}
		failure := leader.Failure()
		if failure == nil || len(failure.Peers) > 0 || !planning.FailedStarting(*failure) {
			continue
		}
		var ranks []store.Instance
		for _, orphan := range orphans {
			if planning.SameGeneration(orphan, leader) {
				ranks = append(ranks, orphan)
			}
		}
		sort.Slice(ranks, func(i, j int) bool { return ranks[i].NodeRank < ranks[j].NodeRank })
		var peers []proto.PeerOutput
		for _, rank := range ranks {
			if len(peers) == proto.MaxFailurePeers {
				break
			}
			lines := c.views.output.LastOutput(rank.UUID, proto.MaxFailureEvidence)
			if len(lines) == 0 {
				continue
			}
			peers = append(peers, proto.PeerOutput{Rank: rank.NodeRank, Node: deployment.nodeName(rank.NodeID), Evidence: lines})
		}
		if _, err := c.store.AddFailurePeers(leader.UUID, peers); err != nil {
			// The followers still go: what they printed is an aid, and the
			// generation's failure is recorded without it.
			c.log.Warn("the other ranks' output was not put on the failure", "dep", leader.DeploymentID, "leader", leader.UUID, "err", err)
		}
	}
}

// nodeName is the display name of one of the deployment's nodes, by ID;
// empty for a node it does not name.
func (d *unitDeployment) nodeName(id uint) string {
	if node := d.nodes[d.nodeUUIDs[id]]; node != nil {
		return node.DisplayName()
	}
	return ""
}
