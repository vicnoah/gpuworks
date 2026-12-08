package hub

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentconn "gpuworks.ai/gpuworks/internal/agent/conn"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The ends ADR 0110 pairs, each in both orders (verification, "order"): the
// first end's reason decides, a later one does nothing, and the lane's fate
// does not depend on which came first. Every pair here retires, so the lane
// is retired once, for the first reason, and a lane already retiring carries
// its tunnel to the end. The second end of "write fails, then the connection
// ends" is GWKS-655: on the code before End, the write closed the lane.
//
//	go test ./internal/server/hub -count=1 -run '^TestSessionEndOutcomeDoesNotDependOnOrder$'
func TestSessionEndOutcomeDoesNotDependOnOrder(t *testing.T) {
	type step struct {
		name     string
		reason   string
		replaces bool
		run      func(t *testing.T, f *sessionEndFixture, old *Session)
	}
	connectionEnds := step{"the agent's ctrl connection ends", retireSessionClosed, false, endAgentGone.end}
	writeFails := step{"a ctrl write fails", endCtrlWriteFailed, false, endWriteFailed.end}
	leaderChanges := step{"the member stops leading", retireLeaderChanged, false, endLeaderChanged.end}
	reconnects := step{"the agent connects again", retireSessionReplaced, true, endReplaced.end}
	for _, pair := range [][2]step{
		{writeFails, connectionEnds},
		{leaderChanges, connectionEnds},
		{leaderChanges, writeFails},
		{reconnects, connectionEnds},
	} {
		for _, order := range [][2]step{{pair[0], pair[1]}, {pair[1], pair[0]}} {
			first, second := order[0], order[1]
			t.Run(first.name+", then "+second.name, func(t *testing.T) {
				t.Parallel()
				f := newSessionEndFixture(t, true, lanesRetiring)
				old := f.h.session(f.uuid)
				first.run(t, f, old)
				select {
				case <-old.closed:
				case <-time.After(sessionEndWait):
					t.Fatal("the first end did not end the session")
				}
				second.run(t, f, old)
				if got := old.endedFor(); got != first.reason {
					t.Fatalf("the session ended for %q, want the first end's %q", got, first.reason)
				}
				f.check(t, old, sessionEndWant{
					lane:          retires(first.reason),
					earlierDrains: true,
					replaced:      first.replaces || second.replaces,
				})
			})
		}
	}
}

// laneAttachGate holds every attachData of a hub at its start until released,
// and reports the first arrival, so a test can end the session between the
// lane's lookup of its session and the attach (ADR 0110 decision 1, "late
// lanes").
type laneAttachGate struct {
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
}

func gateLaneAttach(t *testing.T, h *Hub) *laneAttachGate {
	t.Helper()
	g := &laneAttachGate{arrived: make(chan struct{}, 1), release: make(chan struct{})}
	h.waits.parkedHook = func(site string) {
		if site != waitSiteAttach {
			return
		}
		select {
		case g.arrived <- struct{}{}:
		default:
		}
		<-g.release
	}
	t.Cleanup(g.open)
	return g
}

func (g *laneAttachGate) open() { g.once.Do(func() { close(g.release) }) }

func (g *laneAttachGate) waitArrived(t *testing.T) {
	t.Helper()
	select {
	case <-g.arrived:
	case <-time.After(sessionEndWait):
		t.Fatal("no data lane reached attachData")
	}
}

// A data lane the agent dials (serveDataLane) gets the same outcome whether
// it attaches before its session ends or after: retired for an agent that
// declared retirement, closed otherwise, and never the session's lane once
// the session ended.
//
//	go test ./internal/server/hub -count=1 -run '^TestADialedLaneGetsTheEndsPolicyWhetherItAttachesBeforeOrAfterTheEnd$'
func TestADialedLaneGetsTheEndsPolicyWhetherItAttachesBeforeOrAfterTheEnd(t *testing.T) {
	for _, declared := range []bool{true, false} {
		for _, endFirst := range []bool{true, false} {
			name := map[bool]string{true: "declared", false: "not declared"}[declared] + "/" +
				map[bool]string{true: "end, then attach", false: "attach, then end"}[endFirst]
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := newSessionEndFixture(t, declared, lanesNone)
				old := f.h.session(f.uuid)
				gate := gateLaneAttach(t, f.h)
				// The ack precedes attachData, so the agent's end is up while
				// the server's attach waits at the gate.
				lane := dialDataLane(t, f.srv, proto.DataHello{NodeToken: f.token, SessionID: f.reg.SessionID})
				agent := serveLaneAgent(lane)
				gate.waitArrived(t)
				if endFirst {
					_ = f.ctrl.Close()
					<-old.closed
					gate.open()
					waitFor(t, sessionEndWait, func() bool {
						return len(f.log.lines("data lane attached after its session ended")) == 1
					}, "the late lane to be handled")
					if got := old.DataLaneState(); got != "none" {
						t.Fatalf("a lane attached to a session that had ended: state %q", got)
					}
				} else {
					gate.open()
					waitFor(t, sessionEndWait, func() bool { return old.DataLaneState() == "attached" }, "the lane to attach")
					_ = f.ctrl.Close()
					<-old.closed
				}
				if declared {
					// A lane with no other stream closes once the agent closed
					// its end of the notice, so it got exactly one.
					waitFor(t, sessionEndWait, func() bool { return len(f.log.lines("data lane retired")) == 1 }, "the retirement to finish")
					if lines := f.log.lines("data lane retiring"); len(lines) != 1 || !strings.Contains(lines[0], "reason="+retireSessionClosed) || !strings.Contains(lines[0], "notice=sent") {
						t.Fatalf("retirement lines = %q", lines)
					}
					if n := agent.notices.Load(); n != 1 {
						t.Fatalf("the agent got %d lane.retire notices, want 1", n)
					}
				}
				waitFor(t, sessionEndWait, lane.IsClosed, "the lane to close")
				if !declared {
					if n := agent.notices.Load(); n != 0 {
						t.Fatalf("an agent without the capability got %d lane.retire notices", n)
					}
				}
			})
		}
	}
}

// The data lane the hub dials for a server_dial session gets the same outcome
// whether it attaches before the session ends or after: a server_dial agent
// does not declare retirement, so it is closed, and a lane that arrives after
// the end never becomes the session's lane. A real agent connection serves
// the other end (agent/conn ServeServerDial).
//
//	go test ./internal/server/hub -count=1 -run '^TestAServerDialLaneGetsTheEndsPolicyWhetherItAttachesBeforeOrAfterTheEnd$'
func TestAServerDialLaneGetsTheEndsPolicyWhetherItAttachesBeforeOrAfterTheEnd(t *testing.T) {
	for _, endFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "end, then attach", false: "attach, then end"}[endFirst], func(t *testing.T) {
			t.Parallel()
			st, err := store.Open(filepath.Join(t.TempDir(), "nodes.db"), bus.New())
			if err != nil {
				t.Fatal(err)
			}
			node, token, err := st.CreateNodePending("reverse-late-lane")
			if err != nil {
				t.Fatal(err)
			}
			logs := &retireLog{}
			h := New(st, slog.New(slog.NewTextHandler(logs, nil)))
			t.Cleanup(h.StopSessions)
			gate := gateLaneAttach(t, h)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			agentLog := slog.New(slog.NewTextHandler(io.Discard, nil))
			var mu sync.Mutex
			uuid := ""
			conns := make(chan *agentconn.Conn, 4)
			served := make(chan error, 1)
			go func() {
				served <- agentconn.ServeServerDial(ctx, ln, func() *agentconn.Conn {
					mu.Lock()
					defer mu.Unlock()
					var c *agentconn.Conn
					c = agentconn.New(agentconn.Credentials{NodeUUID: uuid, NodeToken: token, ConnectMode: "server_dial", DataLane: true}, func(id, newToken string) error {
						mu.Lock()
						defer mu.Unlock()
						uuid = id
						if newToken != "" {
							token = newToken
						}
						conns <- c
						return nil
					}, reverseDataHandlers{}, emptyProber{}, agentLog)
					return c
				}, nil)
			}()
			t.Cleanup(func() {
				cancel()
				select {
				case <-served:
				case <-time.After(sessionEndWait):
					t.Error("the agent's listener did not stop")
				}
			})
			mu.Lock()
			bootstrap := token
			mu.Unlock()
			if err := h.DialAgentWithSecret(ctx, ln.Addr().String(), bootstrap); err != nil {
				t.Fatal(err)
			}
			s := h.session(node.UUID)
			if s == nil {
				t.Fatal("no server_dial session")
			}
			agent := <-conns
			agentLane := func() string {
				return proto.ConnectionValue(agent.ConnectionReport(), "connection.data_lane")
			}
			gate.waitArrived(t)
			if endFirst {
				h.Kick(node.UUID)
				<-s.closed
				gate.open()
				waitFor(t, sessionEndWait, func() bool {
					return len(logs.lines("data lane attached after its session ended")) == 1
				}, "the late lane to be handled")
				// A dual-lane server_dial session reads detached before its
				// first lane (hub.go), so the state alone says nothing here.
				s.dataMu.Lock()
				attached := s.data != nil
				s.dataMu.Unlock()
				if attached {
					t.Fatal("a lane attached to a session that had ended")
				}
			} else {
				gate.open()
				waitFor(t, sessionEndWait, func() bool { return s.DataLaneState() == "attached" }, "the lane to attach")
				waitFor(t, sessionEndWait, func() bool { return agentLane() == "attached" }, "the agent to report its lane attached")
				h.Kick(node.UUID)
				<-s.closed
			}
			waitFor(t, sessionEndWait, func() bool { return agentLane() != "attached" }, "the agent to see its lane gone")
			if lines := logs.lines("data lane retiring"); len(lines) != 0 {
				t.Fatalf("a server_dial lane was retired: %q", lines)
			}
		})
	}
}
