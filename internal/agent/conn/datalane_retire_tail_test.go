package conn

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"

	"gpuworks.ai/gpuworks/internal/proto"
)

// heldWrites is the agent's end of a lane whose writes can be held, as a
// connection does whose server is slow to read: what yamux sends waits in
// its send queue.
type heldWrites struct {
	net.Conn
	mu   sync.Mutex
	gate chan struct{}
}

func (h *heldWrites) Write(p []byte) (int, error) {
	h.mu.Lock()
	gate := h.gate
	h.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return h.Conn.Write(p)
}

func (h *heldWrites) hold() {
	h.mu.Lock()
	h.gate = make(chan struct{})
	h.mu.Unlock()
}

func (h *heldWrites) release() {
	h.mu.Lock()
	if h.gate != nil {
		close(h.gate)
		h.gate = nil
	}
	h.mu.Unlock()
}

// A tunnel on a retiring lane that wrote the end of its response and closed
// has left the lane with no stream on the agent's end while those bytes may
// still wait in yamux's send queue: go-yamux takes a closed stream out of
// the session at once, and closing the session drops what is queued. The
// agent therefore does not close a retiring lane because it has no stream
// left; the server, which reads the response last, closes it (ADR 0096,
// decision 3), and the end of the response arrives whole.
//
//	go test -count=20 -run '^TestRetiringLanes_TheEndOfAResponseStillQueuedArrives$' ./internal/agent/conn/
func TestRetiringLanes_TheEndOfAResponseStillQueuedArrives(t *testing.T) {
	a, b := net.Pipe()
	agentConn := &heldWrites{Conn: a}
	agent, err := yamux.Client(agentConn, laneYamuxConfig(proto.LaneData, io.Discard), nil)
	if err != nil {
		t.Fatal(err)
	}
	server, err := yamux.Server(b, laneYamuxConfig(proto.LaneData, io.Discard), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { agentConn.release(); _ = agent.Close(); _ = server.Close() })

	// A tunnel: the server asks, the agent has its request.
	tun, err := server.OpenStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(tun, "request\n"); err != nil {
		t.Fatal(err)
	}
	engineSide, err := agent.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(engineSide).ReadString('\n'); err != nil || line != "request\n" {
		t.Fatalf("request = %q, %v", line, err)
	}

	// The server falls behind: the response's end and the stream's close
	// wait in the agent's send queue, and the lane has no stream left.
	agentConn.hold()
	if _, err := io.WriteString(engineSide, "the end\n"); err != nil {
		t.Fatal(err)
	}
	_ = engineSide.Close()
	if n := agent.NumStreams(); n != 0 {
		t.Fatalf("streams on the agent's end after the close = %d, want 0", n)
	}

	set := NewRetiringLanes(slog.Default())
	t.Cleanup(set.Close)
	set.add(agent)
	// The window in which a lane closed for having no stream would close:
	// the set looks at a lane as soon as it is added.
	select {
	case <-agent.CloseChan():
	case <-time.After(200 * time.Millisecond):
	}
	agentConn.release()

	_ = tun.SetReadDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(tun)
	if line, err := r.ReadString('\n'); err != nil || line != "the end\n" {
		t.Fatalf("the end of the response = %q, %v; want it whole", line, err)
	}
	if _, err := r.ReadString('\n'); !errors.Is(err, io.EOF) {
		t.Fatalf("after the end = %v, want EOF", err)
	}
	if agent.IsClosed() {
		t.Fatal("the agent closed the retiring lane itself")
	}
	// The server has all of it and closes the lane; the agent's end ends and
	// the set forgets it.
	_ = tun.Close()
	_ = server.Close()
	waitFor(t, "the agent end to see the server close", agent.IsClosed)
	waitFor(t, "the set to forget the lane", func() bool { return set.count() == 0 })
}
