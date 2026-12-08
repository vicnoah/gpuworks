package hub

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentconn "gpuworks.ai/gpuworks/internal/agent/conn"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// offlineWrites counts the store's offline writes of one node, from its bus.
type offlineWrites struct {
	n         atomic.Int64
	coalesced func() int64
	st        *store.Store
	// marks receives each drain mark (none) as the subscription reaches it.
	marks chan string
	seq   atomic.Int64
}

// offlineWatchMark is the key of none's drain marks: no node has it.
const offlineWatchMark = "offline-watch-mark"

func watchNodeOffline(t *testing.T, st *store.Store, uuid string) *offlineWrites {
	t.Helper()
	sub := st.Bus.Subscribe(1<<12, "node")
	w := &offlineWrites{coalesced: sub.CoalescedCount, st: st, marks: make(chan string, 16)}
	done := make(chan struct{})
	var drained sync.WaitGroup
	drained.Go(func() {
		for {
			select {
			case <-done:
				return
			case e := <-sub.C():
				if e.Key == uuid && e.Reason == "state:"+store.NodeStateOffline {
					w.n.Add(1)
				}
				if e.Key == offlineWatchMark {
					w.marks <- e.Reason
				}
			}
		}
	})
	t.Cleanup(func() { close(done); drained.Wait(); sub.Close() })
	return w
}

// none fails t when the node was written offline or a node event was merged
// away, so that a write could have been missed.
func (w *offlineWrites) none(t *testing.T) {
	t.Helper()
	// A write publishes before it returns, and one subscription delivers in
	// order: once a mark published now comes through, every write before it
	// has been counted.
	mark := fmt.Sprint(w.seq.Add(1))
	w.st.Bus.Publish(bus.Event{Topic: "node", Key: offlineWatchMark, Reason: mark})
	timeout := time.After(sessionEndWait)
	for seen := ""; seen != mark; {
		select {
		case seen = <-w.marks:
		case <-timeout:
			t.Fatal("the node events never drained")
		}
	}
	if n := w.coalesced(); n != 0 {
		t.Fatalf("%d node events were merged on the bus: an offline write could have been missed", n)
	}
	if n := w.n.Load(); n != 0 {
		t.Fatalf("the node was written offline %d time(s)", n)
	}
}

// The entry member F stops (AgentRelay.Close, as CloseMemberSessions does on
// a member's stop) and the agent comes back through another member G within
// moments: the leader's session through F ends as a connection that ended,
// and the node is never written offline (ADR 0110 decision 11, GWKS-746).
// Real components end to end: the agent's own connection code, two
// AgentRelays reaching the leader's ServeWS over WebSocket with the member
// route's relay mark.
//
//	go test ./internal/server/hub -count=1 -run '^TestARelayedNodeStaysOnlineWhileItsAgentMovesMembers$'
func TestARelayedNodeStaysOnlineWhileItsAgentMovesMembers(t *testing.T) {
	c := newRouteCut(t)
	c.startAgent()
	first, _ := c.session(nil)
	writes := watchNodeOffline(t, c.h.store, c.uuid)
	gone := make(chan struct{})
	var goneOnce sync.Once
	c.h.onNodeGone = func(uuid string) {
		if uuid == c.uuid {
			goneOnce.Do(func() { close(gone) })
		}
	}

	// F stops; the entry hands the agent to G only once the leader has taken
	// the session through F out of its table, so that session ends by its
	// connection, not by being replaced (which writes nothing either way).
	c.f.relay.Close()
	select {
	case <-gone:
	case <-time.After(sessionEndWait):
		t.Fatal("the session through F never left the leader's table")
	}
	switch reason := first.endedFor(); reason {
	case retireSessionClosed, endCtrlWriteFailed:
	default:
		t.Fatalf("the session through F ended as %q, want a connection end", reason)
	}
	writes.none(t)
	c.via.Store(c.g)
	second, _ := c.session(first)
	writes.none(t)
	node, err := c.h.store.NodeByUUID(c.uuid)
	if err != nil {
		t.Fatal(err)
	}
	if node.State != store.NodeStateOnline || c.h.session(c.uuid) != second {
		t.Fatalf("the node is %s, held by the new session %t", node.State, c.h.session(c.uuid) == second)
	}
	for _, line := range c.log.lines("agent disconnected") {
		if strings.Contains(line, "node="+c.uuid) && !strings.Contains(line, "relayed=true") {
			t.Fatalf("the end of a relayed session does not say it was relayed: %s", line)
		}
	}
}

// An agent behind another member that really goes away is not written
// offline when its session ends; the stale sweep writes it once its last
// heartbeat is older than StaleAfter (ADR 0110 decision 11.4).
//
//	go test ./internal/server/hub -count=1 -run '^TestAVanishedRelayedAgentGoesOfflineOnTheStaleSweep$'
func TestAVanishedRelayedAgentGoesOfflineOnTheStaleSweep(t *testing.T) {
	f := newSessionEndFixtureVia(t, true, lanesNone, true)
	old := f.h.session(f.uuid)
	_ = f.ctrl.Close() // the agent and its entry member are gone
	f.check(t, old, sessionEndWant{lane: closesLane, nodeKept: true})

	const staleAfter = 90 * time.Second
	if err := f.h.store.MarkStaleOffline(context.Background(), staleAfter); err != nil {
		t.Fatal(err)
	}
	if node, err := f.h.store.NodeByUUID(f.uuid); err != nil || node.State != store.NodeStateOnline {
		t.Fatalf("a node heard from moments ago was swept: %v, %v", node, err)
	}
	// The sweep reads the wall clock: the last heartbeat is moved back
	// instead.
	if err := f.h.store.TouchNodesAt(map[string]time.Time{f.uuid: time.Now().UTC().Add(-staleAfter - time.Second)}); err != nil {
		t.Fatal(err)
	}
	if err := f.h.store.MarkStaleOffline(context.Background(), staleAfter); err != nil {
		t.Fatal(err)
	}
	if node, err := f.h.store.NodeByUUID(f.uuid); err != nil || node.State != store.NodeStateOffline {
		t.Fatalf("the sweep left the vanished node: %v, %v", node, err)
	}
}

// inProcessRelay is a member's own relay in front of two hubs standing for
// the members that lead in turn: while hub 1 leads, the relay reaches it
// in-process (RelayInProcess), as memberAgentRelay does on the leader.
type inProcessRelay struct {
	hubs   map[uint64]*Hub
	leader atomic.Uint64
	uuid   string
	log    *retireLog
	entry  *httptest.Server
}

func newInProcessRelay(t *testing.T) *inProcessRelay {
	t.Helper()
	r := &inProcessRelay{log: &retireLog{}}
	h1 := newTestHub(t)
	h1.log = slog.New(slog.NewTextHandler(r.log, nil))
	h2 := New(h1.store, slog.New(slog.NewTextHandler(r.log, nil)))
	r.hubs = map[uint64]*Hub{1: h1, 2: h2}
	r.leader.Store(1)
	var token string
	r.uuid, token = newTestNode(t, h1.store)
	attach := func(_ context.Context, lane, sessionID, remote string) (net.Conn, uint64, bool, error) {
		leader := r.leader.Load()
		return r.hubs[leader].RelayInProcess(lane, sessionID, remote), leader, true, nil
	}
	relay := NewAgentRelay(nil, attach, func() (uint64, bool) { return r.leader.Load(), true })
	r.entry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("lane") == proto.LaneData {
			r.hubs[r.leader.Load()].ServeWS(w, req)
			return
		}
		relay.ServeWS(w, req, "198.51.100.7:4242")
	}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	agent := agentconn.New(agentconn.Credentials{ServerURL: r.entry.URL, NodeUUID: r.uuid, NodeToken: token, DataLane: true}, nil, noopHandlers{}, emptyProber{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go func() { defer close(done); _ = agent.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		relay.Close()
		r.entry.Close()
		h1.StopSessions()
		h2.StopSessions()
	})
	return r
}

// session waits for hub id to hold the node's session.
func (r *inProcessRelay) session(t *testing.T, id uint64) *Session {
	t.Helper()
	var s *Session
	waitFor(t, sessionEndWait, func() bool { s = r.hubs[id].session(r.uuid); return s != nil }, "the node's session on the member that leads")
	return s
}

// The relay on the member that led moves the agent to the member that leads
// now before that member's own observation ends its sessions: the session it
// ran in-process ends as leader_changed, not as a closed connection, and the
// node is never written offline (ADR 0110 decision 11, the in-process relay;
// GWKS-746). Without it the move is a session_closed, which writes the node
// offline while the new leader may already hold it.
//
//	go test ./internal/server/hub -count=1 -run '^TestTheInProcessRelayMovingAnAgentEndsItsSessionAsLeaderChanged$'
func TestTheInProcessRelayMovingAnAgentEndsItsSessionAsLeaderChanged(t *testing.T) {
	r := newInProcessRelay(t)
	old := r.session(t, 1)
	if old.path.memberRoute {
		t.Fatal("a session the member's own relay runs counts as relayed over the member route")
	}
	writes := watchNodeOffline(t, r.hubs[1].store, r.uuid)
	gone := make(chan struct{})
	var goneOnce sync.Once
	r.hubs[1].onNodeGone = func(uuid string) {
		if uuid == r.uuid {
			goneOnce.Do(func() { close(gone) })
		}
	}

	r.leader.Store(2) // hub 1 never observes it: the relay moves first
	r.session(t, 2)
	select {
	case <-gone:
	case <-time.After(sessionEndWait):
		t.Fatal("the session on the member that led never left its table")
	}
	if reason := old.endedFor(); reason != retireLeaderChanged {
		t.Fatalf("the session the relay moved ended as %q, want %q", reason, retireLeaderChanged)
	}
	writes.none(t)
	if node, err := r.hubs[2].store.NodeByUUID(r.uuid); err != nil || node.State != store.NodeStateOnline {
		t.Fatalf("the node after the move: %v, %v", node, err)
	}
}

// An agent that leaves while the relay still serves it in-process ends as an
// ordinary closed connection on a direct path: the node is written offline at
// once, as for a direct session (only a move by the relay is a leader change).
//
//	go test ./internal/server/hub -count=1 -run '^TestAnAgentLeavingTheInProcessRelayIsWrittenOffline$'
func TestAnAgentLeavingTheInProcessRelayIsWrittenOffline(t *testing.T) {
	h := newTestHub(t)
	uuid, token := newTestNode(t, h.store)
	attach := func(_ context.Context, lane, sessionID, remote string) (net.Conn, uint64, bool, error) {
		return h.RelayInProcess(lane, sessionID, remote), 1, true, nil
	}
	relay := NewAgentRelay(nil, attach, func() (uint64, bool) { return 1, true })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { relay.ServeWS(w, req, "198.51.100.7:4242") }))
	t.Cleanup(func() { relay.Close(); srv.Close(); h.StopSessions() })
	ctrl, _, synced := dialCtrlLaneWithCaps(t, srv, token, nil)
	<-synced
	old := h.session(uuid)
	if old == nil {
		t.Fatal("no session")
	}
	_ = ctrl.Close()
	waitFor(t, sessionEndWait, func() bool {
		node, err := h.store.NodeByUUID(uuid)
		return err == nil && node.State == store.NodeStateOffline
	}, "the node to be written offline")
	if reason := old.endedFor(); reason != retireSessionClosed {
		t.Fatalf("the session ended as %q, want %q", reason, retireSessionClosed)
	}
}
