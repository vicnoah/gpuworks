//go:build linux && dqlite

package app

import (
	"errors"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// observedMembersOnlyShrink reports a loss of previously observed members.
// A shorter set whose IDs all came from the previous observation is not a new
// publisher. Callers still run the next proof; a definitive failure can close.
func observedMembersOnlyShrink(previous, current []store.ClusterTransportMember) bool {
	if len(previous) == 0 || len(current) == 0 || len(current) >= len(previous) {
		return false
	}
	seen := make(map[uint64]struct{}, len(previous))
	for _, member := range previous {
		seen[member.ID] = struct{}{}
	}
	for _, member := range current {
		if _, ok := seen[member.ID]; !ok {
			return false
		}
	}
	return true
}

// Background contention is not evidence that material changed. The failed
// repair remains pending; this classification grants no authority and does not
// change the finite lifetime of the last complete proof.
func materialReplicationFailureInvalidates(err error) bool {
	if err == nil {
		return false
	}
	// A second cause may describe changed bytes or an uncertain commit. Do not
	// let an unavailable peer or checkpoint hide that failure: a joined cause
	// closes unless every branch on its own would not.
	if harmless, joined := store.EveryBranch(err, func(branch error) bool { return !materialReplicationFailureInvalidates(branch) }); joined {
		return !harmless
	}
	// References newer than this member's publication are the next pass's
	// work (ADR 0095); the self-check still checked every published byte.
	if errors.Is(err, errMaterialInventoryUnpublished) {
		return false
	}
	// A member skipped while this source published is the next pass's work
	// as well, like an unreachable one (ADR 0095 decision 7).
	var pending *materialMemberPending
	if errors.As(err, &pending) {
		return false
	}
	return !materialCheckpointContention(err) && !peerUnreachable(err) && !store.ReplicationUndecided.Unanswered(err)
}
