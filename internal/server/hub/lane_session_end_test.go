package hub

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/libp2p/go-yamux/v5"

	"gpuworks.ai/gpuworks/internal/proto"
)

// dialCtrlLaneWithCaps is dialCtrlLane with the hello declaring caps. A
// background reader keeps the ctrl stream drained and closes synced once the
// desired-state replay has arrived.
func dialCtrlLaneWithCaps(t *testing.T, srv *httptest.Server, token string, caps []string) (ctrlSess *yamux.Session, reg proto.Registered, synced <-chan struct{}) {
	t.Helper()
	return dialCtrlLaneAt(t, srv.URL, token, caps)
}

// dialCtrlLaneAt is dialCtrlLaneWithCaps to a base URL, such as a proxy's in
// front of a test server.
func dialCtrlLaneAt(t *testing.T, baseURL, token string, caps []string) (ctrlSess *yamux.Session, reg proto.Registered, synced <-chan struct{}) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/api/v1/agent/connect?lane=ctrl"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial ctrl: %v", err)
	}
	netConn := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	ysess, err := yamux.Client(netConn, laneYamuxConfig(proto.LaneCtrl, io.Discard), nil)
	if err != nil {
		t.Fatalf("yamux: %v", err)
	}
	t.Cleanup(func() { _ = ysess.Close() })
	ctrl, err := ysess.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("open ctrl: %v", err)
	}
	hdr, _ := json.Marshal(proto.StreamHeader{Kind: proto.StreamCtrl})
	_, _ = ctrl.Write(append(hdr, '\n'))
	_ = json.NewEncoder(ctrl).Encode(proto.Envelope{T: proto.THello, D: mustJSON(t, proto.Hello{ProtoMin: 1, ProtoMax: 1, NodeToken: token, Caps: caps})})
	dec := json.NewDecoder(ctrl)
	readEnvelopeInto(t, dec, proto.TRegistered, &reg)
	readEnvelopeInto(t, dec, proto.THello, nil)
	replayed := make(chan struct{})
	go func() {
		seen := false
		for {
			var env proto.Envelope
			if dec.Decode(&env) != nil {
				return
			}
			if env.T == proto.TStateSync && !seen {
				seen = true
				close(replayed)
			}
		}
	}()
	return ysess, reg, replayed
}

// TestDataLaneEndsWhenItsCtrlConnectionEndsBeforeTheLeaderChangeDrop is the
// teardown order GWKS-645 hit on the member that stopped leading: the relay
// in front of the agent moves to the new leader and closes its end of the
// relayed ctrl connection first, so the session deregisters on its own; the
// member's leader observation runs DropSessions a moment later and finds no
// session to close. The data lane, which the relay does not carry, must not
// outlive its ctrl session (ADR 0024): it closes, or retires for an agent that
// declared the capability (ADR 0096), so the agent dials a new one that the
// new leader's session can take. Left open, the agent keeps using a lane bound
// to a session no member holds and never redials, and every storage transfer
// to the node answers data lane unavailable.
func TestDataLaneEndsWhenItsCtrlConnectionEndsBeforeTheLeaderChangeDrop(t *testing.T) {
	shortRetirePoll(t)
	for _, retires := range []bool{true, false} {
		t.Run(map[bool]string{true: "declared", false: "not_declared"}[retires], func(t *testing.T) {
			h := newTestHub(t)
			logs := &retireLog{}
			h.log = slog.New(slog.NewTextHandler(logs, nil))
			uuid, token := newTestNode(t, h.store)
			srv := httptest.NewServer(http.HandlerFunc(h.ServeWS))
			t.Cleanup(srv.Close)
			t.Cleanup(h.StopSessions)

			var caps []string
			if retires {
				caps = []string{proto.CapDataLaneRetire}
			}
			ctrl, reg, synced := dialCtrlLaneWithCaps(t, srv, token, caps)
			lane := dialDataLane(t, srv, proto.DataHello{NodeToken: token, SessionID: reg.SessionID})
			agent := serveLaneAgent(lane)
			waitFor(t, 5*time.Second, func() bool { return h.DataLaneState(uuid) == "attached" }, "the data lane to attach")

			// The relay closes its end of the ctrl connection; the session
			// deregisters before anything else runs.
			// The session has sent what it sends on connecting, so nothing
			// it writes to the closed ctrl stream ends it by a failed write.
			select {
			case <-synced:
			case <-time.After(5 * time.Second):
				t.Fatal("no desired-state replay on the ctrl stream")
			}
			_ = ctrl.Close()
			waitFor(t, 5*time.Second, func() bool { return h.SessionCount() == 0 }, "the ctrl session to deregister")
			// The leader observation that follows finds nothing to close.
			h.DropSessions()

			select {
			case <-lane.CloseChan():
			case <-time.After(5 * time.Second):
				t.Fatalf("the data lane is still open %s after its ctrl session ended", 5*time.Second)
			}
			if retires {
				if n := agent.notices.Load(); n != 1 {
					t.Fatalf("lane.retire notices = %d, want 1", n)
				}
				waitFor(t, 5*time.Second, func() bool { return len(logs.lines("data lane retired")) == 1 }, "the retirement end line")
				if start := logs.lines("data lane retiring"); len(start) != 1 || !strings.Contains(start[0], "reason="+retireSessionClosed) {
					t.Fatalf("retirement start lines = %q", start)
				}
			} else if n := agent.notices.Load(); n != 0 {
				t.Fatalf("an agent without the capability got %d lane.retire notices", n)
			}
		})
	}
}

// TestHubSessionCleanupEndsTheDataLane covers a ctrl teardown that never runs
// the session's read loop: the hub's own cleanup of an accepted session (a
// server_dial whose caller gave up, for one). Whoever ends the ctrl
// connection, the lane must not outlive the session.
func TestHubSessionCleanupEndsTheDataLane(t *testing.T) {
	h := newTestHub(t)
	t.Cleanup(h.StopSessions)
	_, token := newTestNode(t, h.store)
	serverEnd, agentEnd := net.Pipe()
	t.Cleanup(func() { _ = serverEnd.Close(); _ = agentEnd.Close() })
	go func() {
		agent, err := yamux.Client(agentEnd, laneYamuxConfig(proto.LaneCtrl, io.Discard), nil)
		if err != nil {
			return
		}
		ctrl, err := agent.OpenStream(context.Background())
		if err != nil {
			return
		}
		hdr, _ := json.Marshal(proto.StreamHeader{Kind: proto.StreamCtrl})
		_, _ = ctrl.Write(append(hdr, '\n'))
		hello, _ := json.Marshal(proto.Envelope{T: proto.THello, D: mustJSON(t, proto.Hello{ProtoMin: 1, ProtoMax: 1, NodeToken: token})})
		_, _ = ctrl.Write(append(hello, '\n'))
		_, _ = io.Copy(io.Discard, ctrl)
	}()
	sess, cleanup, err := h.acceptYamuxServer(serverEnd, proto.LaneCtrl, "192.0.2.10:40000")
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	lane, _ := yamuxPairData(t)
	sess.attachData(lane)

	cleanup()

	if !waitClosed(lane) {
		t.Fatal("the data lane is still open after the hub cleaned up its ctrl session")
	}
}

// TestRevokedEndClosesTheLaneOfARetiringSessionOnce pins the order inside
// End: it takes the lane off before it marks the session closed. Marked
// closed first, something waiting on the session could see it ended with its
// lane still on it and end the lane a second time, a retirement where revoked
// means close. The test holds the lane lock while End runs, so the wrong order
// shows as the session marked closed before End could take the lane off.
func TestRevokedEndClosesTheLaneOfARetiringSessionOnce(t *testing.T) {
	shortRetirePoll(t)
	f := &retireFixture{h: newTestHub(t), log: &retireLog{}}
	f.h.log = slog.New(slog.NewTextHandler(f.log, nil))
	uuid, _ := newTestNode(t, f.h.store)
	sess := f.newSession(t, uuid, "sess-a", true)
	lane, agent := f.attachLane(t, sess)

	sess.dataMu.Lock()
	closed := make(chan struct{})
	go func() {
		sess.End(endRevoked)
		close(closed)
	}()
	select {
	case <-sess.closed:
		sess.dataMu.Unlock()
		t.Fatal("End marked the session closed before it took the data lane off")
	case <-time.After(200 * time.Millisecond):
	}
	sess.dataMu.Unlock()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("End did not return")
	}

	if !waitClosed(lane) {
		t.Fatal("End left the data lane open")
	}
	time.Sleep(5 * time.Duration(laneRetirePoll.Load()))
	if n := agent.notices.Load(); n != 0 {
		t.Fatalf("End(revoked) retired the lane as well: %d lane.retire notices", n)
	}
	if lines := f.log.lines("data lane retiring"); len(lines) != 0 {
		t.Fatalf("End(revoked) retired the lane as well: %q", lines)
	}
}

// TestReplayedSessionTakesANewLaneAfterTheOldOneEnded follows GWKS-645 to its
// recovery inside one hub: the relay's ctrl connection ends, the old lane is
// retired, the relay replays the agent's hello under the same session id, and
// the lane the agent dials again with that id attaches to the replayed session.
func TestReplayedSessionTakesANewLaneAfterTheOldOneEnded(t *testing.T) {
	shortRetirePoll(t)
	h := newTestHub(t)
	uuid, token := newTestNode(t, h.store)
	const relayed = "relayed-session-id"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("lane") == proto.LaneCtrl {
			r = r.WithContext(WithRelayedSessionID(r.Context(), relayed))
		}
		h.ServeWS(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(h.StopSessions)
	caps := []string{proto.CapDataLaneRetire}

	ctrl, reg, synced := dialCtrlLaneWithCaps(t, srv, token, caps)
	if reg.SessionID != relayed {
		t.Fatalf("session id = %q, want the relayed %q", reg.SessionID, relayed)
	}
	old := dialDataLane(t, srv, proto.DataHello{NodeToken: token, SessionID: relayed})
	oldAgent := serveLaneAgent(old)
	waitFor(t, 5*time.Second, func() bool { return h.DataLaneState(uuid) == "attached" }, "the first data lane to attach")
	<-synced
	first := h.session(uuid)

	_ = ctrl.Close()
	waitFor(t, 5*time.Second, func() bool { return oldAgent.notices.Load() == 1 }, "the old lane's lane.retire notice")

	_, replay, _ := dialCtrlLaneWithCaps(t, srv, token, caps)
	if replay.SessionID != relayed {
		t.Fatalf("replayed session id = %q, want %q", replay.SessionID, relayed)
	}
	next := h.session(uuid)
	if next == nil || next == first {
		t.Fatal("the replayed session did not take the node")
	}
	if got := next.DataLaneState(); got != "none" {
		t.Fatalf("the replayed session's lane = %q before the agent dials one, want none", got)
	}
	fresh := dialDataLane(t, srv, proto.DataHello{NodeToken: token, SessionID: relayed})
	serveLaneAgent(fresh)
	waitFor(t, 5*time.Second, func() bool { return next.DataLaneState() == "attached" }, "the new lane to attach to the replayed session")
	select {
	case <-old.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatal("the old lane did not close once it carried no stream")
	}
	if fresh.IsClosed() {
		t.Fatal("the new lane closed with the old one")
	}
}
