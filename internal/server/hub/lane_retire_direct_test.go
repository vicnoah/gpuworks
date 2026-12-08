package hub

import (
	"io"
	"net"
	"strings"
	"sync"
	"testing"
)

// slowLink is a TCP path from the agent to the server whose agent-to-server
// direction the test can hold: what the agent sends is kept, not dropped,
// until the test lets it go, as on an uplink slower than a ping's timeout.
// The other direction always carries.
type slowLink struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	gate   chan struct{} // nil while carrying; closed on release
	conns  []net.Conn
}

func newSlowLink(t *testing.T, target string) *slowLink {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &slowLink{ln: ln, target: target}
	go l.serve()
	t.Cleanup(func() {
		_ = ln.Close()
		l.release()
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, conn := range l.conns {
			_ = conn.Close()
		}
	})
	return l
}

func (l *slowLink) serve() {
	for {
		agent, err := l.ln.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", l.target)
		if err != nil {
			_ = agent.Close()
			continue
		}
		l.mu.Lock()
		l.conns = append(l.conns, agent, server)
		l.mu.Unlock()
		go l.up(server, agent)
		go func() { _, _ = io.Copy(agent, server); _ = agent.Close() }()
	}
}

// up copies the agent's bytes to the server, waiting at each write while the
// link is held.
func (l *slowLink) up(server, agent net.Conn) {
	defer server.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := agent.Read(buf)
		if n > 0 {
			l.mu.Lock()
			gate := l.gate
			l.mu.Unlock()
			if gate != nil {
				<-gate
			}
			if _, werr := server.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (l *slowLink) hold() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.gate == nil {
		l.gate = make(chan struct{})
	}
}

func (l *slowLink) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.gate != nil {
		close(l.gate)
		l.gate = nil
	}
}

// A data lane that reached the leader directly, over the agent's own network,
// retires as ADR 0096 says: without a time limit, however slowly the agent
// answers. Its uplink is held for longer than any ping timeout (every
// liveness timer for the lane lapses at once), and the stream on it still runs
// to its end; no liveness check ever asked for a timer on the lane. Only a
// lane another member forwarded is pinged (ADR 0110 decision 10.4).
//
//	go test ./internal/server/hub -count=1 -run '^TestADirectRetiringLaneIsNotClosedForASlowAnswer$'
func TestADirectRetiringLaneIsNotClosedForASlowAnswer(t *testing.T) {
	c := newRouteCut(t)
	c.via.Store(nil)
	link := newSlowLink(t, strings.TrimPrefix(c.entry.URL, "http://"))
	c.dial = "http://" + link.ln.Addr().String()
	c.startAgent()
	old, oldLane := c.session(nil)
	c.clock.mu.Lock()
	c.clock.lapse = func(k *livenessTick) bool { return k.checked == oldLane }
	c.clock.mu.Unlock()
	engine := newChainEngine(t)
	inFlight := c.request(engine)

	link.hold()
	c.h.DropSessions()
	waitFor(t, sessionEndWait, func() bool { return len(c.log.lines("data lane retiring")) == 1 }, "the retirement to start")
	if got := old.endedFor(); got != retireLeaderChanged {
		t.Fatalf("the session ended as %q, want %q", got, retireLeaderChanged)
	}
	link.release()

	close(engine.release)
	inFlight.finish(t, "the stream on the slow direct lane")
	waitFor(t, sessionEndWait, func() bool { return len(c.log.lines("data lane retired")) == 1 }, "the retirement to end")
	if lines := c.log.lines("retiring data lane stopped answering"); len(lines) != 0 {
		t.Fatalf("a direct retiring lane was closed for silence: %q", lines)
	}
	if n := c.clock.timers(oldLane); n != 0 {
		t.Fatalf("a liveness check asked for %d timers on a direct retiring lane", n)
	}
}
