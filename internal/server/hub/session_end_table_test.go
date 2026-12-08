package hub

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Every way an agent session ends, against whether the agent declared lane
// retirement and what data lanes the session has, over a real WebSocket and
// real go-yamux on both lanes. For each cell the table says what becomes of
// the session's current lane (retired with a reason, or closed), of a lane
// already retiring, of the session in the hub and of the node's stored state.
//
// The table holds only cells the code meets, asserted unconditionally. The
// cells open work will add are listed in the comment at the end of this file.
//
//	go test ./internal/server/hub -count=1 -run '^TestEverySessionEndLeavesItsLanesOnce$'

// sessionEndWait bounds each wait for something the session-end tests expect
// to happen. Generous: these tests run in parallel, under -race, on a shared
// machine, and a wait that is met returns at once.
const sessionEndWait = 30 * time.Second

// The session's lanes when it ends.
const (
	lanesNone     = "no data lane"
	lanesAttached = "data lane attached"
	lanesDetached = "data lane gone before the end"
	// lanesRetiring is an attached lane beside an earlier one that is still
	// retiring with a tunnel open; only an agent that declared retirement
	// has one.
	lanesRetiring = "data lane attached, an earlier one retiring"
)

// What the end does to the current lane.
type lanePolicy struct {
	// retire is the reason the lane is retired for; empty closes it. A
	// retired lane gets one lane.retire notice and one start line naming the
	// reason; a closed one gets neither.
	retire string
}

var (
	closesLane = lanePolicy{}
	retires    = func(reason string) lanePolicy { return lanePolicy{retire: reason} }
)

type sessionEndWant struct {
	lane lanePolicy
	// earlierDrains: a lane that was already retiring carries its tunnel to
	// the end; otherwise it closes with the session.
	earlierDrains bool
	// replaced: a new session holds the node afterwards; otherwise none does.
	replaced bool
	// node is the node's stored state afterwards; empty is not asserted.
	node string
	// nodeKept: the end writes nothing to the node's state, which stays as the
	// session left it (online).
	nodeKept bool
}

// sessionEnd is one way a session ends. old is the session that ends; the
// fixture holds the agent's ends of its connections.
type sessionEnd struct {
	name string
	end  func(t *testing.T, f *sessionEndFixture, old *Session)
	// memberRoute: the agent's connections reach the hub over the member
	// route, marked as another member's relay marks them.
	memberRoute bool
}

// overMemberRoute is end for a session another member relays to the hub.
func overMemberRoute(end sessionEnd) sessionEnd {
	end.name += ", over the member route"
	end.memberRoute = true
	return end
}

var (
	endAgentGone = sessionEnd{name: "session_closed: the agent's ctrl connection ends", end: func(t *testing.T, f *sessionEndFixture, _ *Session) {
		_ = f.ctrl.Close()
	}}
	endWriteFailed = sessionEnd{name: "ctrl_write_failed: a ctrl write fails", end: func(t *testing.T, _ *sessionEndFixture, old *Session) {
		if old.isClosed() {
			// Ended already: End closed the real ctrl stream, so a write
			// fails on it as it is. Swapping the stream now would race End,
			// which may still be closing it.
			if err := old.writeCtrl([]byte("{}\n")); err == nil {
				t.Fatal("a ctrl write on an ended session succeeded")
			}
			return
		}
		// As once the relay in front of the agent tears down its end of the
		// connection (GWKS-655): go-yamux resets every stream of the closed
		// session with ErrStreamReset wrapping the connection's error
		// (session.go, Session.close). A peer's FIN alone does not fail a write.
		failCtrlWrite(t, old, fmt.Errorf("%w: connection closed: %w", yamux.ErrStreamReset, io.EOF))
	}}
	endWriteTimeout = sessionEnd{name: "ctrl_write_timeout: a ctrl write times out", end: func(t *testing.T, _ *sessionEndFixture, old *Session) {
		failCtrlWrite(t, old, yamux.ErrTimeout)
	}}
	endLeaderChanged = sessionEnd{name: "leader_changed: the member stops leading", end: func(_ *testing.T, f *sessionEndFixture, _ *Session) {
		f.h.DropSessions()
	}}
	endReplaced = sessionEnd{name: "session_replaced: the agent connects again", end: func(t *testing.T, f *sessionEndFixture, _ *Session) {
		_, _, synced := dialCtrlLaneWithCaps(t, f.srv, f.token, f.caps)
		<-synced
	}}
	// A business generation that closes on a member that keeps running.
	endStopped = sessionEnd{name: "stopped: the hub stops its sessions", end: func(_ *testing.T, f *sessionEndFixture, _ *Session) {
		f.h.StopSessions()
	}}
	endKicked = sessionEnd{name: "revoked: the node is kicked", end: func(_ *testing.T, f *sessionEndFixture, _ *Session) {
		f.h.Kick(f.uuid)
	}}
	// What the leader's check of a relayed session does once a ping goes
	// unanswered; the check itself, over a cut member route, is in
	// relay_liveness_test.go.
	endRelayGone = sessionEnd{name: "relay_lost: a relayed session stops answering pings", end: func(_ *testing.T, _ *sessionEndFixture, old *Session) {
		old.endLostRelay()
	}}
	// The server process stops (GWKS-744): the App marks the hub before it
	// closes anything, then closes the connections and stops the sessions
	// (App.stopRun), in either order.
	endServerStops = sessionEnd{name: "stopping: the server process stops its sessions", end: func(_ *testing.T, f *sessionEndFixture, _ *Session) {
		f.h.MarkStopping()
		f.h.StopSessions()
	}}
	endServerClosesConns = sessionEnd{name: "stopping: the connection closes while the server process stops", end: func(_ *testing.T, f *sessionEndFixture, _ *Session) {
		f.h.MarkStopping()
		_ = f.ctrl.Close()
	}}
	endServerFailsWrite = sessionEnd{name: "stopping: a ctrl write fails while the server process stops", end: func(t *testing.T, f *sessionEndFixture, old *Session) {
		f.h.MarkStopping()
		endWriteFailed.end(t, f, old)
	}}
	// A relayed session whose member route went silent is not the stop's
	// doing: it keeps relay_lost while the process stops.
	endRelayGoneWhileStopping = sessionEnd{name: "relay_lost: a relayed session stops answering pings while the server process stops", end: func(t *testing.T, f *sessionEndFixture, old *Session) {
		f.h.MarkStopping()
		endRelayGone.end(t, f, old)
	}}
)

// The ends of a session another member relays over the member route (ADR
// 0110 decision 11): a connection that only ended keeps the node, since the
// hub cannot tell the agent leaving the entry member from that member
// stopping; revoked and a ctrl write timeout still write it offline.
var (
	endRouteAgentGone    = overMemberRoute(endAgentGone)
	endRouteWriteFailed  = overMemberRoute(endWriteFailed)
	endRouteWriteTimeout = overMemberRoute(endWriteTimeout)
	endRouteKicked       = overMemberRoute(endKicked)
	endRouteRelayGone    = overMemberRoute(endRelayGone)
)

var sessionEnds = []sessionEnd{endAgentGone, endWriteFailed, endWriteTimeout, endLeaderChanged, endReplaced, endStopped, endKicked, endRelayGone, endServerStops, endServerClosesConns, endServerFailsWrite, endRelayGoneWhileStopping,
	endRouteAgentGone, endRouteWriteFailed, endRouteWriteTimeout, endRouteKicked, endRouteRelayGone}

type sessionEndCell struct {
	end      sessionEnd
	declared bool
	lanes    string
	want     sessionEndWant
}

// sessionEndTable is the table: end, then declared, then lanes.
var sessionEndTable = func() []sessionEndCell {
	var cells []sessionEndCell
	row := func(end sessionEnd, declared bool, want sessionEndWant, lanes ...string) {
		for _, l := range lanes {
			cells = append(cells, sessionEndCell{end: end, declared: declared, lanes: l, want: want})
		}
	}
	offline, online := store.NodeStateOffline, store.NodeStateOnline
	all := []string{lanesNone, lanesAttached, lanesDetached}
	withRetiring := append(append([]string{}, all...), lanesRetiring)

	// Declared: the lane outlives the session only to finish its streams.
	row(endAgentGone, true, sessionEndWant{lane: retires(retireSessionClosed), earlierDrains: true, node: offline}, withRetiring...)
	row(endWriteFailed, true, sessionEndWant{lane: retires("ctrl_write_failed"), earlierDrains: true, node: offline}, withRetiring...)
	// A ctrl the agent stopped reading for 30 s: the agent is in an unknown
	// state, so its lane closes and the gateway retries elsewhere (ADR 0110 T1).
	row(endWriteTimeout, true, sessionEndWant{lane: closesLane, earlierDrains: true, node: offline}, withRetiring...)
	// A member that stops leading writes nothing to the node: the new leader
	// may already have marked it online (ADR 0110 decision 2).
	row(endLeaderChanged, true, sessionEndWant{lane: retires(retireLeaderChanged), earlierDrains: true, nodeKept: true}, withRetiring...)
	row(endReplaced, true, sessionEndWant{lane: retires(retireSessionReplaced), earlierDrains: true, replaced: true, node: online}, withRetiring...)
	// Stopping cancels the session work first, so the lane is closed rather
	// than retired, even for an agent that declared retirement.
	row(endStopped, true, sessionEndWant{lane: closesLane, node: offline}, withRetiring...)
	// A node whose credentials were taken back or that was deleted carries
	// no traffic on any lane: a retiring one closes too, its tunnel with it.
	row(endKicked, true, sessionEndWant{lane: closesLane, node: offline}, withRetiring...)
	// The path the relayed session took is gone, and its lane most likely
	// with it: closed, so its tunnels fail at once and the gateway retries
	// (ADR 0110 decision 10). A lane already retiring runs on while it
	// answers pings. A stopping process does not change that.
	row(endRelayGone, true, sessionEndWant{lane: closesLane, earlierDrains: true, node: offline}, withRetiring...)
	row(endRelayGoneWhileStopping, true, sessionEndWant{lane: closesLane, earlierDrains: true, node: offline}, withRetiring...)
	// A server process that stops writes nothing to the node: the agent comes
	// back to the next process, and until then its deployments keep their
	// last state (ADR 0074, 2026-12-04 amendment). Stopped session work closes
	// the lanes as above; a connection that closes first retires them.
	row(endServerStops, true, sessionEndWant{lane: closesLane, nodeKept: true}, withRetiring...)
	row(endServerClosesConns, true, sessionEndWant{lane: retires(endStopping), earlierDrains: true, nodeKept: true}, withRetiring...)
	row(endServerFailsWrite, true, sessionEndWant{lane: retires(endStopping), earlierDrains: true, nodeKept: true}, withRetiring...)
	// Over the member route the lanes go as for the same end of a direct
	// session; only the node differs (ADR 0110 decision 11).
	row(endRouteAgentGone, true, sessionEndWant{lane: retires(retireSessionClosed), earlierDrains: true, nodeKept: true}, withRetiring...)
	row(endRouteWriteFailed, true, sessionEndWant{lane: retires("ctrl_write_failed"), earlierDrains: true, nodeKept: true}, withRetiring...)
	row(endRouteRelayGone, true, sessionEndWant{lane: closesLane, earlierDrains: true, nodeKept: true}, withRetiring...)
	row(endRouteWriteTimeout, true, sessionEndWant{lane: closesLane, earlierDrains: true, node: offline}, withRetiring...)
	row(endRouteKicked, true, sessionEndWant{lane: closesLane, node: offline}, withRetiring...)

	// Not declared: the lane closes with the session, whatever ends it.
	row(endAgentGone, false, sessionEndWant{lane: closesLane, node: offline}, all...)
	row(endWriteFailed, false, sessionEndWant{lane: closesLane, node: offline}, all...)
	row(endWriteTimeout, false, sessionEndWant{lane: closesLane, node: offline}, all...)
	row(endKicked, false, sessionEndWant{lane: closesLane, node: offline}, all...)
	row(endRelayGone, false, sessionEndWant{lane: closesLane, node: offline}, all...)
	row(endRelayGoneWhileStopping, false, sessionEndWant{lane: closesLane, node: offline}, all...)
	row(endLeaderChanged, false, sessionEndWant{lane: closesLane, nodeKept: true}, all...)
	row(endReplaced, false, sessionEndWant{lane: closesLane, replaced: true, node: online}, all...)
	row(endStopped, false, sessionEndWant{lane: closesLane, node: offline}, all...)
	row(endServerStops, false, sessionEndWant{lane: closesLane, nodeKept: true}, all...)
	row(endServerClosesConns, false, sessionEndWant{lane: closesLane, nodeKept: true}, all...)
	row(endServerFailsWrite, false, sessionEndWant{lane: closesLane, nodeKept: true}, all...)
	row(endRouteAgentGone, false, sessionEndWant{lane: closesLane, nodeKept: true}, all...)
	row(endRouteWriteFailed, false, sessionEndWant{lane: closesLane, nodeKept: true}, all...)
	row(endRouteRelayGone, false, sessionEndWant{lane: closesLane, nodeKept: true}, all...)
	row(endRouteWriteTimeout, false, sessionEndWant{lane: closesLane, node: offline}, all...)
	row(endRouteKicked, false, sessionEndWant{lane: closesLane, node: offline}, all...)
	return cells
}()

func TestEverySessionEndLeavesItsLanesOnce(t *testing.T) {
	for _, cell := range sessionEndTable {
		name := fmt.Sprintf("%s/%s/%s", cell.end.name, map[bool]string{true: "declared", false: "not declared"}[cell.declared], cell.lanes)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSessionEndFixtureVia(t, cell.declared, cell.lanes, cell.end.memberRoute)
			old := f.h.session(f.uuid)
			if old == nil {
				t.Fatal("no session holds the node before the end")
			}
			cell.end.end(t, f, old)
			f.check(t, old, cell.want)
		})
	}
}

// Each end has a cell for both answers to the capability, and every cell's
// lanes are a lane state; a lane already retiring needs the capability.
func TestSessionEndTableNamesItsCells(t *testing.T) {
	seen := map[string]bool{}
	for _, cell := range sessionEndTable {
		key := fmt.Sprintf("%s|%t|%s", cell.end.name, cell.declared, cell.lanes)
		if seen[key] {
			t.Fatalf("cell %s is listed twice", key)
		}
		seen[key] = true
		switch cell.lanes {
		case lanesNone, lanesAttached, lanesDetached:
		case lanesRetiring:
			if !cell.declared {
				t.Fatalf("cell %s: only an agent that declared retirement has a retiring lane", key)
			}
		default:
			t.Fatalf("cell %s: %q is not a lane state", key, cell.lanes)
		}
	}
	for _, end := range sessionEnds {
		if !seen[fmt.Sprintf("%s|%t|%s", end.name, false, lanesAttached)] {
			t.Errorf("end %q has no cell", end.name)
		}
	}
}

// failingCtrlWrites is a ctrl stream whose writes fail with err. Reads and
// Close reach the real stream.
type failingCtrlWrites struct {
	io.ReadWriteCloser
	err error
}

func (f failingCtrlWrites) Write([]byte) (int, error) { return 0, f.err }

// failCtrlWrite makes the session's next ctrl write fail with err.
func failCtrlWrite(t *testing.T, s *Session, err error) {
	t.Helper()
	s.writeMu.Lock()
	s.ctrl = failingCtrlWrites{ReadWriteCloser: s.ctrl, err: err}
	s.writeMu.Unlock()
	if got := s.writeCtrl([]byte("{}\n")); !errors.Is(got, err) {
		t.Fatalf("the ctrl write returned %v, want %v", got, err)
	}
}

type sessionEndFixture struct {
	h     *Hub
	log   *retireLog
	srv   *httptest.Server
	uuid  string
	token string
	caps  []string
	ctrl  *yamux.Session
	reg   proto.Registered
	// lane is the session's current lane at the end, nil without one.
	lane  *yamux.Session
	agent *laneAgent
	// earlier is the lane already retiring, with tunnel open on it.
	earlier      *yamux.Session
	tunnel       net.Conn
	agentTunnel  *yamux.Stream
	retiringSeen int
	// gone is closed when the hub reports the node's session gone
	// (onNodeGone), right after it wrote the node offline or chose not to.
	gone chan struct{}
}

func newSessionEndFixture(t *testing.T, declared bool, lanes string) *sessionEndFixture {
	t.Helper()
	return newSessionEndFixtureVia(t, declared, lanes, false)
}

// newSessionEndFixtureVia is newSessionEndFixture with the agent's
// connections arriving over the member route when memberRoute is set: every
// one carries the relay mark, as serveForwarded marks them.
func newSessionEndFixtureVia(t *testing.T, declared bool, lanes string, memberRoute bool) *sessionEndFixture {
	t.Helper()
	shortRetirePoll(t)
	f := &sessionEndFixture{h: newTestHub(t), log: &retireLog{}}
	f.h.log = slog.New(slog.NewTextHandler(f.log, nil))
	f.uuid, f.token = newTestNode(t, f.h.store)
	f.gone = make(chan struct{})
	var goneOnce sync.Once
	f.h.onNodeGone = func(uuid string) {
		if uuid == f.uuid {
			goneOnce.Do(func() { close(f.gone) })
		}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if memberRoute {
			r = r.WithContext(WithRelayedSessionID(r.Context(), r.Header.Get("X-Test-Relayed-Session")))
		}
		f.h.ServeWS(w, r)
	}))
	t.Cleanup(f.srv.Close)
	t.Cleanup(f.h.StopSessions)
	if declared {
		f.caps = []string{proto.CapDataLaneRetire}
	}
	var synced <-chan struct{}
	f.ctrl, f.reg, synced = dialCtrlLaneWithCaps(t, f.srv, f.token, f.caps)
	select {
	case <-synced:
	case <-time.After(sessionEndWait):
		t.Fatal("no desired-state replay on the ctrl stream")
	}
	attach := func() (*yamux.Session, *laneAgent) {
		t.Helper()
		lane := dialDataLane(t, f.srv, proto.DataHello{NodeToken: f.token, SessionID: f.reg.SessionID})
		agent := serveLaneAgent(lane)
		waitFor(t, sessionEndWait, func() bool {
			s := f.h.session(f.uuid)
			if s == nil {
				return false
			}
			s.dataMu.Lock()
			defer s.dataMu.Unlock()
			return s.data != nil && !s.data.IsClosed() && len(s.lanes) > 0
		}, "the data lane to attach")
		return lane, agent
	}
	switch lanes {
	case lanesNone:
	case lanesAttached:
		f.lane, f.agent = attach()
	case lanesDetached:
		lane, _ := attach()
		_ = lane.Close()
		waitFor(t, sessionEndWait, func() bool { return f.h.DataLaneState(f.uuid) == "detached" }, "the data lane to detach")
	case lanesRetiring:
		var earlierAgent *laneAgent
		f.earlier, earlierAgent = attach()
		ctx, cancel := context.WithTimeout(context.Background(), sessionEndWait)
		defer cancel()
		var err error
		if f.tunnel, err = f.h.session(f.uuid).openStream(ctx, proto.StreamHeader{Kind: proto.StreamTunnel, Dst: "127.0.0.1:1"}); err != nil {
			t.Fatal(err)
		}
		f.agentTunnel = <-earlierAgent.tunnels
		f.lane, f.agent = attach()
		waitFor(t, sessionEndWait, func() bool { return earlierAgent.notices.Load() == 1 }, "the earlier lane's lane.retire notice")
		// The retirement writes its "data lane retiring" line only after the
		// notice went out (retireLane), so the agent can count the notice
		// first. Wait for the line too: check skips the lines this fixture
		// produced, and a late one would otherwise be read as the end's.
		waitFor(t, sessionEndWait, func() bool {
			n := 0
			for _, line := range f.log.lines("data lane retiring") {
				if strings.Contains(line, "session_id="+f.reg.SessionID) && strings.Contains(line, "reason="+retireLaneReplaced) {
					n++
				}
			}
			return n == 1
		}, "the earlier lane's retiring line")
		f.retiringSeen = 1
		if f.earlier.IsClosed() {
			t.Fatal("the earlier lane closed under its open tunnel")
		}
	default:
		t.Fatalf("unknown lane state %q", lanes)
	}
	return f
}

func (f *sessionEndFixture) check(t *testing.T, old *Session, want sessionEndWant) {
	t.Helper()
	select {
	case <-old.closed:
	case <-time.After(sessionEndWait):
		t.Fatal("the session did not end")
	}
	mine := func(msg string) []string {
		var out []string
		for _, line := range f.log.lines(msg) {
			if strings.Contains(line, "session_id="+f.reg.SessionID) {
				out = append(out, line)
			}
		}
		return out
	}
	retiring := func() []string { return mine("data lane retiring") }
	if f.lane != nil {
		if !waitClosed(f.lane) {
			waitFor(t, sessionEndWait, f.lane.IsClosed, "the session's data lane to end")
		}
		switch {
		case want.lane.retire != "":
			// The retirement's last line is written once it returned: the
			// notice went out before it, and nothing of this lane's end is
			// left to run.
			waitFor(t, sessionEndWait, func() bool {
				for _, line := range mine("data lane retired") {
					if strings.Contains(line, "reason="+want.lane.retire) {
						return true
					}
				}
				return false
			}, "the lane's retirement to finish")
			// The server opened the notice (notice=sent) and only
			// half-closed it: the lane, with no other stream left, stays
			// open until the agent has read the notice and closed its end,
			// so the agent counts exactly one (ADR 0096 decision 3).
			notices, lines := f.agent.notices.Load(), retiring()[f.retiringSeen:]
			if notices != 1 || len(lines) != 1 || !strings.Contains(lines[0], "reason="+want.lane.retire) || !strings.Contains(lines[0], "notice=sent") {
				t.Fatalf("the lane was not retired once for %s with its notice sent: %d notices, lines %q", want.lane.retire, notices, lines)
			}
		default:
			if notices, lines := f.agent.notices.Load(), retiring()[f.retiringSeen:]; notices != 0 || len(lines) != 0 {
				t.Fatalf("the lane was retired, want closed: %d notices, lines %q", notices, lines)
			}
			// A second end of the same lane may write its line only after
			// the lane closed; the end of all session work below shows it.
		}
	} else if lines := retiring()[f.retiringSeen:]; len(lines) != 0 {
		t.Fatalf("a session without a current lane retired one: %q", lines)
	}

	if f.earlier != nil {
		if want.earlierDrains {
			// The engine's next part arrives, the client's bytes reach the
			// agent, and the lane closes only once the tunnel ends.
			if _, err := io.WriteString(f.agentTunnel, "part\n"); err != nil {
				t.Fatalf("agent write on the retiring lane's tunnel: %v", err)
			}
			if line, err := bufio.NewReader(f.tunnel).ReadString('\n'); err != nil || line != "part\n" {
				t.Fatalf("tunnel on the retiring lane = %q, %v", line, err)
			}
			if f.earlier.IsClosed() {
				t.Fatal("the retiring lane closed under its open tunnel")
			}
			_ = f.agentTunnel.Close()
			_ = f.tunnel.Close()
		}
		waitFor(t, sessionEndWait, f.earlier.IsClosed, "the earlier lane to close")
	}

	waitFor(t, sessionEndWait, func() bool {
		cur := f.h.session(f.uuid)
		if want.replaced {
			return cur != nil && cur != old
		}
		return cur == nil
	}, "the hub's table to settle")
	if want.node != "" {
		waitFor(t, sessionEndWait, func() bool {
			node, err := f.h.store.NodeByUUID(f.uuid)
			return err == nil && node.State == want.node
		}, "the node to be "+want.node)
	}
	if want.nodeKept {
		// The hub reports the node gone after it wrote the node offline or
		// chose not to, so one read then is the end's last word.
		select {
		case <-f.gone:
		case <-time.After(sessionEndWait):
			t.Fatal("the hub never reported the node's session gone")
		}
		node, err := f.h.store.NodeByUUID(f.uuid)
		if err != nil {
			t.Fatal(err)
		}
		if node.State != store.NodeStateOnline {
			t.Fatalf("the end wrote the node's state: %s", node.State)
		}
	}

	// Stopping waits for every piece of session work, every retirement
	// included, to return: whatever the end started has now run. A second
	// end of the session's lane would have written a second line, and a lane
	// left in the retiring index would still be there; StopSessions itself
	// retires nothing (its begin fails) and empties the index of what it
	// closes.
	f.h.StopSessions()
	wantLines := f.retiringSeen
	if f.lane != nil && want.lane.retire != "" {
		wantLines++
	}
	if lines := retiring(); len(lines) != wantLines {
		t.Fatalf("the session's lanes were retired %d times, want %d: %q", len(lines), wantLines, lines)
	}
	f.h.retiring.mu.Lock()
	left := len(f.h.retiring.byNode)
	f.h.retiring.mu.Unlock()
	if left != 0 {
		t.Fatalf("the retiring index kept %d node(s) after all session work ended", left)
	}
}

// Cells open work will add, each in the change that makes it true, failing
// before that change. This list is documentation; nothing reads it.
//
//   - ADR 0110, "handshake_failed", with the refusal of a hub that does not
//     hold sessions: the session never holds the node, no lane attaches, and
//     the node's state is not written. A lane that reaches a session ended
//     this way is closed (TestALaneAttachedAfterTheEndGetsTheEndsPolicy).
//   - ADR 0110, the end of 1000 sessions on a leader change with a blocking
//     store: every ctrl and lane ends within a second.
//   - ADR 0110, the offline write: for session_closed, ctrl_write_failed and
//     ctrl_write_timeout, only while the hub holds sessions, after one wait
//     for an observation that started after the end, on a cluster hub.
//   - A lane that attaches after the end, on serveDataLane and on the
//     server_dial dial path, is in session_end_order_test.go: it needs a
//     seam between the lane's lookup of its session and the attach.
//   - ADR 0110, a relayed session's ends (AgentRelay moving to another
//     member, AgentRelay.Close, DropAll) and the server_dial ctrl end, all
//     session_closed.
