package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// fakeLeadershipNode answers as a database node does: Leader errors while
// the node cannot be reached, a transfer moves the leadership or fails.
type fakeLeadershipNode struct {
	leader      uint64
	leaderErr   error
	afterLeader uint64
	// pendingPolls is how many answers after a transfer name no leader yet,
	// the first of them pollErr when set, before afterLeader is named.
	pendingPolls int
	pollErr      error
	voters       int
	votersErr    error
	transferErr  error
	transferWait bool
	transfers    int
	closed       bool
}

func (n *fakeLeadershipNode) Leader(ctx context.Context) (uint64, error) {
	if n.leaderErr != nil {
		return 0, n.leaderErr
	}
	if n.transfers > 0 && n.transferErr == nil && !n.transferWait {
		if n.pendingPolls > 0 {
			n.pendingPolls--
			if err := n.pollErr; err != nil {
				n.pollErr = nil
				return 0, err
			}
			return 0, nil
		}
		return n.afterLeader, nil
	}
	return n.leader, nil
}

func (n *fakeLeadershipNode) OtherVoters(context.Context) (int, error) {
	return n.voters, n.votersErr
}

func (n *fakeLeadershipNode) TransferToAnyVoter(ctx context.Context) error {
	n.transfers++
	if n.transferWait {
		// The node keeps leading until it gives up; the caller's bound ends
		// the wait first.
		<-ctx.Done()
		return ctx.Err()
	}
	return n.transferErr
}

func (n *fakeLeadershipNode) Close() error {
	n.closed = true
	return nil
}

func handoverRecords(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestHandOverLeadership(t *testing.T) {
	const self = 7
	refused := errors.New("leadership transfer failed")
	cases := []struct {
		name      string
		node      *fakeLeadershipNode
		openErr   error
		transfers int
		// msg, code and reason of the one record.
		msg, code, reason string
		leader            float64
		// errHas is text the record's err must contain.
		errHas string
	}{
		{name: "leader hands over", node: &fakeLeadershipNode{leader: self, afterLeader: 9, voters: 2}, transfers: 1,
			msg: "database leadership handed over", code: messages.ErrorClusterLeadershipHandedOver, leader: 9},
		{name: "successor named after a few polls", node: &fakeLeadershipNode{leader: self, afterLeader: 9, voters: 2, pendingPolls: 3, pollErr: errors.New("no answer")}, transfers: 1,
			msg: "database leadership handed over", code: messages.ErrorClusterLeadershipHandedOver, leader: 9},
		{name: "stepped down but nobody takes over", node: &fakeLeadershipNode{leader: self, afterLeader: 0, voters: 2}, transfers: 1,
			msg: "database leadership not handed over", code: messages.ErrorClusterLeadershipNotHandedOver, reason: handoverNoSuccessor},
		{name: "stepped down and the node stops answering", node: &fakeLeadershipNode{leader: self, afterLeader: 0, voters: 2, pendingPolls: 1 << 20, pollErr: errors.New("no answer")}, transfers: 1,
			msg: "database leadership not handed over", code: messages.ErrorClusterLeadershipNotHandedOver, reason: handoverNoSuccessor, errHas: "no answer"},
		{name: "follower skips", node: &fakeLeadershipNode{leader: 9, voters: 2},
			msg: "database leadership handover skipped", code: messages.ErrorClusterLeadershipHandoverSkipped, reason: handoverNotLeader, leader: 9},
		{name: "no leader known skips", node: &fakeLeadershipNode{leader: 0, voters: 2},
			msg: "database leadership handover skipped", code: messages.ErrorClusterLeadershipHandoverSkipped, reason: handoverNotLeader},
		{name: "only voter skips", node: &fakeLeadershipNode{leader: self, voters: 0},
			msg: "database leadership handover skipped", code: messages.ErrorClusterLeadershipHandoverSkipped, reason: handoverNoOtherVoter},
		{name: "node not reached", openErr: errors.New("connection refused"),
			msg: "database leadership not handed over", code: messages.ErrorClusterLeadershipNotHandedOver, reason: handoverNodeUnreachable},
		{name: "leader not answered", node: &fakeLeadershipNode{leaderErr: errors.New("no answer")},
			msg: "database leadership not handed over", code: messages.ErrorClusterLeadershipNotHandedOver, reason: handoverNodeUnreachable},
		{name: "configuration not answered", node: &fakeLeadershipNode{leader: self, votersErr: errors.New("no answer")},
			msg: "database leadership not handed over", code: messages.ErrorClusterLeadershipNotHandedOver, reason: handoverNodeUnreachable},
		{name: "transfer refused", node: &fakeLeadershipNode{leader: self, voters: 2, transferErr: refused}, transfers: 1,
			msg: "database leadership not handed over", code: messages.ErrorClusterLeadershipNotHandedOver, reason: handoverRefused},
		{name: "transfer cut by the connection deadline", node: &fakeLeadershipNode{leader: self, voters: 2, transferErr: fmt.Errorf("call transfer: %w", os.ErrDeadlineExceeded)}, transfers: 1,
			msg: "database leadership not handed over", code: messages.ErrorClusterLeadershipNotHandedOver, reason: handoverTimedOut},
		{name: "transfer outlasts the bound", node: &fakeLeadershipNode{leader: self, voters: 2, transferWait: true}, transfers: 1,
			msg: "database leadership not handed over", code: messages.ErrorClusterLeadershipNotHandedOver, reason: handoverTimedOut},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&logs, nil))
			began := time.Now()
			handOverLeadership(self, 100*time.Millisecond, func(context.Context) (leadershipNode, error) {
				if tc.openErr != nil {
					return nil, tc.openErr
				}
				return tc.node, nil
			}, log)
			if elapsed := time.Since(began); elapsed > 2*time.Second {
				t.Fatalf("the handover outlasted its bound: %s", elapsed)
			}
			if tc.node != nil {
				if !tc.node.closed {
					t.Fatal("the connection to the node was left open")
				}
				if tc.node.transfers != tc.transfers {
					t.Fatalf("transfers = %d, want %d", tc.node.transfers, tc.transfers)
				}
			}
			records := handoverRecords(t, &logs)
			if len(records) != 1 {
				t.Fatalf("records = %v, want one", records)
			}
			r := records[0]
			if r["msg"] != tc.msg || r["code"] != tc.code || r["member"] != float64(self) {
				t.Fatalf("record = %v", r)
			}
			if _, ok := r["duration_ms"].(float64); !ok {
				t.Fatalf("record has no duration_ms: %v", r)
			}
			wantLevel := "WARN"
			if tc.code != messages.ErrorClusterLeadershipNotHandedOver {
				wantLevel = "INFO"
			}
			if r["level"] != wantLevel {
				t.Fatalf("level = %v, want %s", r["level"], wantLevel)
			}
			var wantReason any
			if tc.reason != "" {
				wantReason = tc.reason
			}
			if r["reason"] != wantReason {
				t.Fatalf("reason = %v, want %v", r["reason"], wantReason)
			}
			if tc.leader != 0 && r["leader"] != tc.leader {
				t.Fatalf("leader = %v, want %v", r["leader"], tc.leader)
			}
			if tc.errHas != "" {
				if e, _ := r["err"].(string); !strings.Contains(e, tc.errHas) {
					t.Fatalf("err = %v, want it to contain %q", r["err"], tc.errHas)
				}
			}
			if tc.leader == 0 && r["leader"] != nil {
				t.Fatalf("leader = %v, want none", r["leader"])
			}
		})
	}
}

// The handover waits at most the longest election timer, and a fast tier
// still gets time for the connection to its node.
func TestHandoverBoundIsTheLongestElectionTimer(t *testing.T) {
	for _, tc := range []struct {
		tier storagetier.Tier
		want time.Duration
	}{
		{storagetier.Standard, handoverFloor},
		{"slow-storage@160ms", 4800 * time.Millisecond},
		{"slow-storage@200ms", 6 * time.Second},
	} {
		_, longest := tc.tier.ElectionTimer()
		if got := handoverBound(tc.tier); got != tc.want || got < longest {
			t.Fatalf("handoverBound(%s) = %s, want %s (longest election timer %s)", tc.tier, got, tc.want, longest)
		}
	}
}
