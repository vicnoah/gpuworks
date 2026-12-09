package cluster

import (
	"context"
	"errors"
	"fmt"
	"net"
)

// RaftProgress is what one database node answered about its own Raft
// progress (docs/adr/0109-member-serving-state.md decision 16). The values
// are the node's own at the moment it answered; none of them is the leader's
// unless the node is the leader.
type RaftProgress struct {
	// ID is the node that answered.
	ID uint64
	// State is one of the RaftState* values.
	State string
	Term  uint64
	// Leader is the leader this node knows; 0 when it knows none.
	Leader uint64
	// Commit is the highest entry this node knows to be committed, Stored
	// the last entry on its own disk and Applied the last entry applied to
	// its state machine.
	Commit, Stored, Applied uint64
}

// raftProgressWords is the answer's length: version, id, state, term,
// leader, commit, stored, applied.
const raftProgressWords = 8

// The Raft states a node answers with, in the order of their wire values.
const (
	RaftStateUnavailable = "unavailable"
	RaftStateFollower    = "follower"
	RaftStateCandidate   = "candidate"
	RaftStateLeader      = "leader"
)

var raftStates = []string{RaftStateUnavailable, RaftStateFollower, RaftStateCandidate, RaftStateLeader}

// RaftProgressUnusable is an answer that is not this question's answer from
// the member asked: another node's, another version, or values that cannot
// be a node's own. Detail says which, for a person to read.
type RaftProgressUnusable struct{ Detail string }

func (u *RaftProgressUnusable) Error() string { return "unusable raft progress answer: " + u.Detail }

func unusable(format string, args ...any) error {
	return &RaftProgressUnusable{Detail: fmt.Sprintf(format, args...)}
}

// ReadRaftProgress asks the database node at address for its own Raft
// progress (CLUSTER format 3) on a connection of its own and checks that the
// answer is from the node id the caller expects. The dial must authenticate
// the member transport. A node that predates the question answers with a
// failure, returned as a *NodeFailure; there is no fallback.
func ReadRaftProgress(ctx context.Context, address string, id uint64, dial func(context.Context, string) (net.Conn, error)) (RaftProgress, error) {
	if id == 0 {
		return RaftProgress{}, errors.New("raft progress requires the id of the member asked")
	}
	body, err := askCluster(ctx, address, dial, 3, 3, "raft progress")
	if err != nil {
		return RaftProgress{}, err
	}
	return decodeRaftProgress(body, id)
}

func decodeRaftProgress(body []byte, id uint64) (RaftProgress, error) {
	if len(body) != raftProgressWords*8 {
		return RaftProgress{}, unusable("%d bytes, want %d", len(body), raftProgressWords*8)
	}
	values := make([]uint64, raftProgressWords)
	offset := 0
	for i := range values {
		value, err := quorumProofWord(body, &offset)
		if err != nil {
			return RaftProgress{}, err
		}
		values[i] = value
	}
	if values[0] != 1 {
		return RaftProgress{}, unusable("version %d", values[0])
	}
	if values[1] != id {
		return RaftProgress{}, unusable("answered by node %d, not %d", values[1], id)
	}
	if values[2] >= uint64(len(raftStates)) {
		return RaftProgress{}, unusable("unknown state %d", values[2])
	}
	progress := RaftProgress{
		ID: values[1], State: raftStates[values[2]], Term: values[3], Leader: values[4],
		Commit: values[5], Stored: values[6], Applied: values[7],
	}
	if progress.Applied > progress.Commit {
		return RaftProgress{}, unusable("applied %d beyond its commit index %d", progress.Applied, progress.Commit)
	}
	return progress, nil
}
