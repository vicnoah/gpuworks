package hub

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"

	agentconn "gpuworks.ai/gpuworks/internal/agent/conn"
	"gpuworks.ai/gpuworks/internal/proto"
)

// retireChain is the path ADR 0096 changes, with real components end to end:
// the agent's own connection code (conn.Conn) with its process set of
// retiring lanes, an AgentRelay carrying the agent's ctrl lane to whichever
// hub leads, two Hubs over one store (the cluster's shared database), and an
// entry that hands a data lane to the hub leading when it is dialed and
// leaves it there.
//
// What stands in for production here: the entry's data-lane hand-over is a
// direct call into the leading hub's ServeWS, and the relay reaches a hub
// through an in-process pipe; the leader change is the test calling the old
// hub's DropSessions. The same chain through memberForward.proxyTo and the
// relay's dial over the mutual-TLS member route is
// TestLeaderChangeThroughTheMemberRouteKeepsTheOpenInferenceStream
// (internal/server/app, linux && dqlite); this one also covers the relay
// coming back with the same session id, which that fixture cannot cut.
type retireChain struct {
	t      *testing.T
	hubs   map[uint64]*Hub
	leader atomic.Uint64
	relay  *AgentRelay
	entry  *httptest.Server
	uuid   string
	token  string

	mu    sync.Mutex
	links []*relayLink // newest last
	// dataConns are the entry's connections that carried a data lane, as
	// the server end sees them, newest last: the test can hold what the
	// server writes on one (lane_retire_notice_test.go).
	dataConns []*holdableConn
}

// relayLink is one relay-to-hub connection that the test can cut on the
// relay's side only, leaving the hub's end half open as a member link that
// stopped without the leader noticing.
type relayLink struct {
	relay, hub net.Conn // the relay's pipe end, the hub's in-process relay end (RelayInProcess)
	a, b       net.Conn // the forwarder's ends
}

func (l *relayLink) cut() { _ = l.relay.Close(); _ = l.a.Close() }

func (l *relayLink) close() { l.cut(); _ = l.b.Close(); _ = l.hub.Close() }

func newRetireChain(t *testing.T) *retireChain {
	t.Helper()
	shortRetirePoll(t)
	h1 := newTestHub(t)
	h2 := New(h1.store, slog.Default())
	c := &retireChain{t: t, hubs: map[uint64]*Hub{1: h1, 2: h2}}
	c.uuid, c.token = newTestNode(t, h1.store)
	c.leader.Store(1)
	attach := func(_ context.Context, lane, sessionID, remote string) (net.Conn, uint64, bool, error) {
		leader := c.leader.Load()
		relaySide, a := net.Pipe()
		b := c.hubs[leader].RelayInProcess(lane, sessionID, remote)
		go func() { _, _ = io.Copy(b, a) }()
		go func() { _, _ = io.Copy(a, b) }()
		// The relay's end is the forwarder's pipe, not the hub's: it cannot
		// mark a move (MoveAway), as a relay on another member cannot.
		link := &relayLink{relay: relaySide, hub: b, a: a, b: b}
		c.mu.Lock()
		c.links = append(c.links, link)
		c.mu.Unlock()
		return relaySide, leader, true, nil
	}
	c.relay = NewAgentRelay(nil, attach, func() (uint64, bool) { return c.leader.Load(), true })
	c.entry = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("lane") == proto.LaneData {
			if conn, ok := r.Context().Value(entryConnKey{}).(*holdableConn); ok {
				c.mu.Lock()
				c.dataConns = append(c.dataConns, conn)
				c.mu.Unlock()
			}
			c.hubs[c.leader.Load()].ServeWS(w, r)
			return
		}
		c.relay.ServeWS(w, r, "198.51.100.7:4242")
	}))
	c.entry.Listener = holdableListener{c.entry.Listener}
	c.entry.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, entryConnKey{}, conn)
	}
	c.entry.Start()
	t.Cleanup(func() {
		c.relay.Close()
		c.mu.Lock()
		for _, link := range c.links {
			link.close()
		}
		c.mu.Unlock()
		c.entry.Close()
		h1.StopSessions()
		h2.StopSessions()
	})
	return c
}

// startAgent runs the agent against the entry, as the agent process does.
func (c *retireChain) startAgent() *agentconn.RetiringLanes {
	c.t.Helper()
	return c.startAgentLogging(slog.Default())
}

// startAgentLogging is startAgent with the agent logging to log.
func (c *retireChain) startAgentLogging(log *slog.Logger) *agentconn.RetiringLanes {
	c.t.Helper()
	set := agentconn.NewRetiringLanes(log)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	agent := agentconn.New(agentconn.Credentials{ServerURL: c.entry.URL, NodeUUID: c.uuid, NodeToken: c.token, DataLane: true}, nil, noopHandlers{}, emptyProber{}, log)
	agent.SetRetiringLanes(set)
	go func() { defer close(done); _ = agent.Run(ctx) }()
	c.t.Cleanup(func() { cancel(); <-done; set.Close() })
	return set
}

func (c *retireChain) lane(id uint64) *yamux.Session {
	s := c.hubs[id].session(c.uuid)
	if s == nil {
		return nil
	}
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	return s.data
}

func (c *retireChain) waitLane(id uint64, not *yamux.Session) *yamux.Session {
	c.t.Helper()
	var lane *yamux.Session
	waitFor(c.t, 10*time.Second, func() bool {
		lane = c.lane(id)
		return lane != nil && lane != not && !lane.IsClosed()
	}, "a data lane on the leading hub")
	return lane
}

// chainEngine answers each request with a first part at once and a second
// once release closes: a streamed completion still running when its lane is
// retired.
type chainEngine struct {
	addr    string
	release chan struct{}
}

func newChainEngine(t *testing.T) *chainEngine {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	e := &chainEngine{addr: ln.Addr().String(), release: make(chan struct{})}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if _, err := bufio.NewReader(conn).ReadString('\n'); err != nil {
					return
				}
				_, _ = io.WriteString(conn, "part1\n")
				<-e.release
				_, _ = io.WriteString(conn, "part2\n")
			}()
		}
	}()
	return e
}

type chainRequest struct {
	conn net.Conn
	in   *bufio.Reader
}

// request opens a tunnel through hub id and reads the engine's first part.
func (c *retireChain) request(id uint64, engine *chainEngine) *chainRequest {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := c.hubs[id].OpenTunnel(ctx, c.uuid, engine.addr)
	if err != nil {
		c.t.Fatalf("open a tunnel through hub %d: %v", id, err)
	}
	if _, err := io.WriteString(conn, "request\n"); err != nil {
		c.t.Fatal(err)
	}
	r := &chainRequest{conn: conn, in: bufio.NewReader(conn)}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if line, err := r.in.ReadString('\n'); err != nil || line != "part1\n" {
		c.t.Fatalf("first part through hub %d = %q, %v", id, line, err)
	}
	return r
}

// finish reads the rest of the answer: the second part and a clean end.
func (r *chainRequest) finish(t *testing.T, what string) {
	t.Helper()
	_ = r.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if line, err := r.in.ReadString('\n'); err != nil || line != "part2\n" {
		t.Fatalf("%s: second part = %q, %v", what, line, err)
	}
	if _, err := r.in.ReadString('\n'); !errors.Is(err, io.EOF) {
		t.Fatalf("%s: end = %v, want EOF", what, err)
	}
	_ = r.conn.Close()
}

// A slow inference stream open when the leader changes runs to its end on
// the old leader's retired lane, while the agent's next lane goes to the new
// leader and new requests take it.
func TestRetireChainLeaderChangeKeepsTheOpenStream(t *testing.T) {
	c := newRetireChain(t)
	set := c.startAgent()
	old := c.waitLane(1, nil)
	engine := newChainEngine(t)
	slow := c.request(1, engine)

	c.leader.Store(2)
	c.hubs[1].DropSessions() // what the old leader's next observation does
	fresh := c.waitLane(2, old)
	if old.IsClosed() {
		t.Fatal("the old leader closed the lane under the open stream")
	}
	next := c.request(2, engine)
	if n := c.hubs[2].CtrlDataPlaneStreamCount(c.uuid); n != 0 {
		t.Fatalf("the new leader carried %d data-plane streams on ctrl", n)
	}
	if c.hubs[1].Online(c.uuid) {
		t.Fatal("the old leader still holds the node's session")
	}

	close(engine.release)
	slow.finish(t, "the stream open across the leader change")
	next.finish(t, "the request after the change")
	waitFor(t, 10*time.Second, old.IsClosed, "the retired lane to close after its stream")
	waitFor(t, 10*time.Second, func() bool { return !fresh.IsClosed() && c.lane(2) == fresh }, "the new lane to stay")
	_ = set
}

// The relay reconnecting to the same leader with the same session id (its
// member link broke without the leader noticing) replaces the session there;
// the agent, which saw no disconnect, learns from the notice on its lane and
// dials a new one, while the open stream finishes on the old.
func TestRetireChainSameSessionAgainKeepsTheOpenStream(t *testing.T) {
	c := newRetireChain(t)
	c.startAgent()
	old := c.waitLane(1, nil)
	first := c.hubs[1].session(c.uuid)
	engine := newChainEngine(t)
	slow := c.request(1, engine)

	c.mu.Lock()
	link := c.links[len(c.links)-1]
	c.mu.Unlock()
	link.cut()
	waitFor(t, 10*time.Second, func() bool {
		s := c.hubs[1].session(c.uuid)
		return s != nil && s != first
	}, "the relay's new session on the same leader")
	if again := c.hubs[1].session(c.uuid); again.sessionID != first.sessionID {
		t.Fatalf("the relay came back as %q, want the same session %q", again.sessionID, first.sessionID)
	}
	c.waitLane(1, old)
	next := c.request(1, engine)

	close(engine.release)
	slow.finish(t, "the stream open across the replacement")
	next.finish(t, "the request after the replacement")
	waitFor(t, 10*time.Second, old.IsClosed, "the retired lane to close after its stream")
}
