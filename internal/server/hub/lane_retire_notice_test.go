package hub

import (
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// holdableListener hands out connections whose writes the test can hold.
type holdableListener struct{ net.Listener }

func (l holdableListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &holdableConn{Conn: conn, closed: make(chan struct{})}, nil
}

// entryConnKey carries the entry's connection to its handler.
type entryConnKey struct{}

// holdableConn is the server end of an entry connection: while held, what
// the server writes waits, as on a link that stalls toward the agent, and
// yamux's frames wait in its send queue. Closing it ends the wait.
type holdableConn struct {
	net.Conn
	mu     sync.Mutex
	gate   chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (h *holdableConn) Write(p []byte) (int, error) {
	h.mu.Lock()
	gate := h.gate
	h.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-h.closed:
			return 0, net.ErrClosed
		}
	}
	return h.Conn.Write(p)
}

func (h *holdableConn) Close() error {
	h.once.Do(func() { close(h.closed) })
	return h.Conn.Close()
}

func (h *holdableConn) hold() {
	h.mu.Lock()
	h.gate = make(chan struct{})
	h.mu.Unlock()
}

func (h *holdableConn) release() {
	h.mu.Lock()
	if h.gate != nil {
		close(h.gate)
		h.gate = nil
	}
	h.mu.Unlock()
}

// A retired lane with no stream left stays open until the agent has read
// the lane.retire notice and closed its end, however late the notice gets
// there (ADR 0096 decision 3, GWKS-702). The server's writes toward the
// agent are held while the lane is retired, so the notice, its header and
// its half-close wait in yamux's send queue, and the server looks at the
// lane every 20ms meanwhile; go-yamux's Session.Close drops that queue. A
// lane closed at zero streams there loses the notice: the agent sees its
// lane end rather than retire, reports a data-lane transport failure and
// redials without the quick retries that follow a retirement. Here the
// agent must take the retirement path: the retire line and no failure.
//
//	go test -race -count=20 -run '^TestRetireChainIdleLaneNoticeArrivesBeforeTheClose$' ./internal/server/hub/
func TestRetireChainIdleLaneNoticeArrivesBeforeTheClose(t *testing.T) {
	c := newRetireChain(t)
	hubLog := &retireLog{}
	c.hubs[1].log = slog.New(slog.NewTextHandler(hubLog, nil))
	agentLog := &retireLog{}
	c.startAgentLogging(slog.New(slog.NewTextHandler(agentLog, nil)))
	old := c.waitLane(1, nil)
	first := c.hubs[1].session(c.uuid)
	c.mu.Lock()
	dataConn := c.dataConns[len(c.dataConns)-1]
	link := c.links[len(c.links)-1]
	c.mu.Unlock()
	failuresBefore := len(dataLaneFailures(agentLog))

	// The relay comes back to the same leader with the same session id: the
	// agent sees no disconnect, and only the notice on its idle lane tells
	// it to dial a new one.
	dataConn.hold()
	link.cut()
	waitFor(t, 10*time.Second, func() bool {
		s := c.hubs[1].session(c.uuid)
		return s != nil && s != first
	}, "the relay's new session on the same leader")
	waitFor(t, 10*time.Second, func() bool {
		for _, line := range hubLog.lines("data lane retiring") {
			if strings.Contains(line, "notice=sent") {
				return true
			}
		}
		return false
	}, "the notice to be queued on the retired lane")
	// Many looks at the lane while the notice waits in the send queue.
	time.Sleep(50 * laneRetirePollNow())
	if old.IsClosed() {
		dataConn.release()
		t.Fatal("the server closed the retired lane before the agent read its notice")
	}
	dataConn.release()

	waitFor(t, 10*time.Second, func() bool { return len(agentLog.lines("the server retired the data lane; dialing a new one")) == 1 }, "the agent to act on the notice")
	waitFor(t, 10*time.Second, old.IsClosed, "the server to close the retired lane once the agent closed the notice")
	c.waitLane(1, old)
	if failures := dataLaneFailures(agentLog)[failuresBefore:]; len(failures) != 0 {
		t.Fatalf("the agent reported data-lane failures for a retired lane: %q", failures)
	}
}

// laneRetirePollNow is the period at which retired lanes are looked at.
func laneRetirePollNow() time.Duration { return time.Duration(laneRetirePoll.Load()) }

// dataLaneFailures are the agent's data-lane failure events.
func dataLaneFailures(log *retireLog) []string {
	var out []string
	for _, line := range log.lines("connection_event_v1") {
		if strings.Contains(line, "lane=data") && strings.Contains(line, "outcome=failed") {
			out = append(out, line)
		}
	}
	return out
}
