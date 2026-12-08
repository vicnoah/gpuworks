package hub

import (
	"encoding/json"
	"net"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// replaySession registers a session for uuid whose first full replay has not
// run yet, as serveSession leaves it, and decodes what reaches its agent.
func replaySession(t *testing.T, h *Hub, uuid string) (*Session, <-chan proto.Envelope) {
	t.Helper()
	left, right := net.Pipe()
	s := newSession(h, nil, left)
	s.NodeUUID = uuid
	h.mu.Lock()
	h.sessions[uuid] = s
	h.mu.Unlock()
	frames := make(chan proto.Envelope, 8)
	go func() {
		defer close(frames)
		decoder := json.NewDecoder(right)
		for {
			var frame proto.Envelope
			if decoder.Decode(&frame) != nil {
				return
			}
			frames <- frame
		}
	}()
	t.Cleanup(func() { s.End(endRevoked); _ = right.Close() })
	return s, frames
}

// A node is online from the moment its session registers, while its first
// full replay is built afterwards on its own goroutine: InitialStateSettled
// tells the two apart, so a caller that writes rows "once the node is online"
// can wait until that replay can no longer carry them.
func TestInitialStateSettledWaitsForTheFirstReplay(t *testing.T) {
	h := newTestHub(t)
	if h.InitialStateSettled("no-such-node") {
		t.Fatal("a node without a session reported its initial state settled")
	}
	uuid, _ := newTestNode(t, h.store)
	// Every replay slot taken: the replay waits, as on a loaded server.
	h.pushLimiter = make(chan struct{}, 1)
	h.pushLimiter <- struct{}{}
	s, frames := replaySession(t, h, uuid)
	done := make(chan error, 1)
	go func() { done <- s.pushInitialState() }()
	time.Sleep(100 * time.Millisecond)
	if !h.Online(uuid) {
		t.Fatal("the session is registered but the node is not online")
	}
	if h.InitialStateSettled(uuid) {
		t.Fatal("initial state reported settled while its replay waits for a slot")
	}
	<-h.pushLimiter
	select {
	case frame := <-frames:
		if frame.T != proto.TStateSync {
			t.Fatalf("first frame = %s, want the full replay", frame.T)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the replay was not sent once a slot freed")
	}
	if err := <-done; err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !h.InitialStateSettled(uuid) {
		t.Fatal("initial state not settled after the replay was sent")
	}
}

// A replay that cannot be built still ends the wait: the session releases its
// buffered updates either way, and a later push is what reaches the agent.
func TestInitialStateSettledAfterAFailedReplay(t *testing.T) {
	h := newTestHub(t)
	s, frames := replaySession(t, h, "node-without-a-row")
	if err := s.pushInitialState(); err == nil {
		t.Fatal("replay for a node without a row succeeded")
	}
	select {
	case frame := <-frames:
		t.Fatalf("a failed replay sent %s", frame.T)
	default:
	}
	if !h.InitialStateSettled("node-without-a-row") {
		t.Fatal("a failed first replay left the initial state unsettled")
	}
}
