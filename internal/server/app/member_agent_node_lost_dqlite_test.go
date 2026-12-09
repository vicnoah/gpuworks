//go:build linux && dqlite

package app

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// A leader cut off from the majority still observes itself as leader for a
// while, and the agents the entry sends it came straight to its hub: the
// data lane's token check and the control connection's registration both
// read the database, which waits for the majority, so the agent was held
// until the cut healed (63 s in the leader-isolated scenario) and was then
// answered by a member that no longer led (GWKS-921). Once its database
// node has lost the majority, or known no leader past the hold, the member
// refuses every agent connection at once with 503 no_known_leader, as
// readyz answers then; within the hold (an ordinary election) it serves
// them as before.
//
//	GPUWORKS_DQLITE_BIN=<helper> go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestAMemberWhoseNodeKnowsNoLeaderRefusesAgentConnections$'
func TestAMemberWhoseNodeKnowsNoLeaderRefusesAgentConnections(t *testing.T) {
	var node atomic.Pointer[cluster.NodeLeader]
	node.Store(&cluster.NodeLeader{Known: true})
	var reached atomic.Int32
	c := newForwardClusterWith(t, func(m *forwardMember) {
		m.forward.readiness = &memberReadiness{
			node: func() cluster.NodeLeader { return *node.Load() },
			hold: 2 * time.Second,
			now:  time.Now,
		}
		// The hub's data lane: it would read the node token, and the read
		// waits for the majority.
		m.agentConnect = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached.Add(1)
			http.Error(w, "held by the database", http.StatusServiceUnavailable)
		})
	}, 1, 2)
	leader := c.members[1]
	relay := &fakeLeaderSessions{}
	relayAgentsThrough(leader, relay)
	c.lead(1)

	// dial returns the status and refusal code of one agent connect. A
	// refusal must be the answer the agent's connect already handles: the
	// closed member's 503 with the code and Retry-After (current agents
	// come back after it, older ones back off as from any failed connect;
	// internal/agent/conn and internal/agent/app pin both).
	dial := func(lane string) (int, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		url := "ws" + strings.TrimPrefix(leader.public.URL, "http") + agentConnectPath
		if lane != "" {
			url += "?lane=" + lane
		}
		//nolint:bodyclose // coder/websocket.Dial owns handshake bodies.
		ws, resp, err := websocket.Dial(ctx, url, nil)
		if err == nil {
			_ = ws.CloseNow()
			return http.StatusSwitchingProtocols, ""
		}
		if resp == nil {
			t.Fatalf("agent dial on lane %q: %v", lane, err)
		}
		if refusal := resp.Header.Get(businessRefusalHeader); refusal != "" {
			if got, want := resp.Header.Get("Retry-After"), strconv.Itoa(proto.ConnectRetryAfterSeconds); got != want {
				t.Fatalf("refusal %s on lane %q has Retry-After %q, want %q", refusal, lane, got, want)
			}
			if got := resp.Header.Get("Cache-Control"); got != "no-store" {
				t.Fatalf("refusal %s on lane %q has Cache-Control %q, want no-store", refusal, lane, got)
			}
		}
		return resp.StatusCode, resp.Header.Get(businessRefusalHeader)
	}

	// The node knows its leader: the data lane reaches the hub.
	if status, _ := dial(proto.LaneData); status != http.StatusServiceUnavailable || reached.Load() != 1 {
		t.Fatalf("a data lane on a leader whose node knows its leader = %d, reached the hub %d times; want it to reach the hub", status, reached.Load())
	}

	// The node lost the majority: refused on every lane before the hub.
	node.Store(&cluster.NodeLeader{Since: time.Now(), NoMajority: true})
	for _, lane := range []string{proto.LaneData, proto.LaneCtrl, ""} {
		if status, refusal := dial(lane); status != http.StatusServiceUnavailable || refusal != refusalNoKnownLeader {
			t.Fatalf("agent connection on lane %q with the node cut off from the majority = %d %q, want 503 %s", lane, status, refusal, refusalNoKnownLeader)
		}
	}
	if reached.Load() != 1 || relay.attached.Load() != 0 || leader.forward.agents.relay.Count() != 0 {
		t.Fatalf("refused agent connections reached the hub %d times, attached %d sessions, %d relayed; want none",
			reached.Load()-1, relay.attached.Load(), leader.forward.agents.relay.Count())
	}

	// Without a leader past the hold: refused as well.
	node.Store(&cluster.NodeLeader{Since: time.Now().Add(-3 * time.Second)})
	if status, refusal := dial(proto.LaneData); status != http.StatusServiceUnavailable || refusal != refusalNoKnownLeader {
		t.Fatalf("a data lane with the node past the hold = %d %q, want 503 %s", status, refusal, refusalNoKnownLeader)
	}

	// Within the hold, as during an ordinary election: served as before.
	node.Store(&cluster.NodeLeader{Since: time.Now()})
	if status, _ := dial(proto.LaneData); status != http.StatusServiceUnavailable || reached.Load() != 2 {
		t.Fatalf("a data lane with the node within the hold = %d, reached the hub %d times; want it to reach the hub", status, reached.Load())
	}
	if status, _ := dial(proto.LaneCtrl); status != http.StatusSwitchingProtocols {
		t.Fatalf("a control connection with the node within the hold = %d, want it relayed", status)
	}
}
