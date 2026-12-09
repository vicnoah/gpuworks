package conn

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestDataLane_AnUnansweredHelloIsDialledAgain asserts that a data hello the
// server never answers ends the attempt after dataLaneAckWait, and the agent
// dials the lane again with its usual backoff, the ctrl connection
// untouched. A leader cut off from the majority accepted the lane and held
// it on a database read until the cut healed, 63 s without a data lane
// (GWKS-921).
func TestDataLane_AnUnansweredHelloIsDialledAgain(t *testing.T) {
	s := &laneTestServer{sessionID: "sess-1", muteData: true}
	_, stop := runAgainst(t, s, true)
	if hellos := waitHellos(s, 2, dataLaneAckWait+5*time.Second); len(hellos) < 2 {
		t.Fatalf("%d data hellos %s after the first went unanswered, want the lane dialled again", len(hellos), dataLaneAckWait+5*time.Second)
	}
	times := s.helloTimestamps()
	s.mu.Lock()
	hangups := append([]time.Time(nil), s.dataHangups...)
	s.mu.Unlock()
	if len(hangups) == 0 {
		t.Fatal("the agent dialled again without hanging up the unanswered lane")
	}
	if waited := hangups[0].Sub(times[0]); waited < dataLaneAckWait-500*time.Millisecond || waited > dataLaneAckWait+time.Second {
		t.Fatalf("the agent hung up the unanswered lane after %s, want about %s", waited, dataLaneAckWait)
	}
	if redial := times[1].Sub(hangups[0]); redial > 3*time.Second {
		t.Fatalf("the lane was dialled again %s after the hang-up, want the first backoff step", redial)
	}
	if err := stop(); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Run ended with %v; an unanswered data hello must not end the ctrl connection", err)
	}
}
