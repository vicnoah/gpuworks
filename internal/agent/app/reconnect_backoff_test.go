package app

import (
	"context"
	"errors"
	"testing"
	"time"
)

var (
	policyStart   = time.Date(2026, 12, 4, 3, 22, 39, 0, time.UTC)
	errNoAnswer   = errors.New("connection reset by peer")
	neverServed   = time.Duration(0)
	servedLong    = servedBeforeFastReconnect
	servedBriefly = time.Second
)

// lowest draws the bottom of every random range, highest the top.
func lowest(int64) int64    { return 0 }
func highest(n int64) int64 { return n - 1 }
func testPolicy(random func(int64) int64) *reconnectPolicy {
	p := newReconnectPolicy()
	p.random = random
	return p
}

// A session that was served is followed by a reconnect within the fast
// window, drawn at random, instead of the one-second base delay: that second
// was added to every agent reconnect, and the request that hit it waited it
// out.
func TestReconnectDelayFastAfterAServedSession(t *testing.T) {
	for i := 0; i < 50; i++ {
		p := newReconnectPolicy()
		d := p.next(policyStart, true, servedLong, errNoAnswer)
		if d < 0 || d >= fastReconnectWindow {
			t.Fatalf("delay after a served session = %v, want 0-%v", d, fastReconnectWindow)
		}
	}
	if d := testPolicy(highest).next(policyStart, true, servedLong, nil); d != fastReconnectWindow-1 {
		t.Fatalf("the window's top = %v", d)
	}
}

// The fast reconnect replaces the first tick of the sequence, not the whole
// sequence: a session the server drops again soon after accepting it waits
// the usual 1s, 2s, 4s...
func TestReconnectDelayKeepsTheBackoffForSessionsDroppedSoon(t *testing.T) {
	p := testPolicy(lowest)
	p.next(policyStart, true, servedLong, nil)
	now := policyStart
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second} {
		now = now.Add(time.Second)
		if d := p.next(now, true, servedBriefly, errNoAnswer); d != want {
			t.Fatalf("delay %d after an accept-then-drop = %v, want %v", i, d, want)
		}
	}
}

// An agent that never had a session served keeps the exponential sequence,
// unjittered, up to and at the 30s cap.
func TestReconnectDelayNeverServedKeepsTheSequence(t *testing.T) {
	p := testPolicy(lowest)
	now := policyStart
	want := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
		16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second,
	}
	for i, w := range want {
		now = now.Add(w)
		if d := p.next(now, false, neverServed, errNoAnswer); d != w {
			t.Fatalf("delay %d = %v, want %v", i, d, w)
		}
	}
	if p.backoff.cur != 30*time.Second {
		t.Fatalf("backoff cursor = %v, want it capped at 30s", p.backoff.cur)
	}
}

// After a served session ended, a connect that gets no answer from the
// control plane (behind an entry that takes not-ready members out of its
// pool, all of them during a full outage) waits 1, 2, 4, 5, 5 ... s, each
// drawn from its upper half, for recentLossWindow; then the usual sequence.
func TestReconnectDelayCappedWhileTheLossIsRecent(t *testing.T) {
	for name, random := range map[string]func(int64) int64{"lowest": lowest, "highest": highest} {
		t.Run(name, func(t *testing.T) {
			p := testPolicy(random)
			now := policyStart
			p.next(now, true, servedLong, nil)
			steps := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second, 5 * time.Second}
			for i, step := range steps {
				d := p.next(now, false, neverServed, errNoAnswer)
				low, high := step/2, step
				if d < low || d > high {
					t.Fatalf("wait %d = %v, want %v-%v", i, d, low, high)
				}
				now = now.Add(d)
			}
			// Past the window the sequence goes on where it was.
			now = policyStart.Add(recentLossWindow)
			if d := p.next(now, false, neverServed, errNoAnswer); d != 30*time.Second {
				t.Fatalf("past the window = %v, want the 30s the sequence reached", d)
			}
		})
	}
}

// While the loss is recent, a session the server accepts and drops at once
// still climbs the full sequence: the cap is for connects that got no answer,
// not for a server that answers and drops.
func TestReconnectDelayAcceptThenDropIsNotCappedByARecentLoss(t *testing.T) {
	p := testPolicy(lowest)
	p.next(policyStart, true, servedLong, nil)
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second} {
		if d := p.next(policyStart.Add(time.Minute), true, 0, errNoAnswer); d != want {
			t.Fatalf("accept-then-drop %d = %v, want %v", i, d, want)
		}
	}
}

// draw without an injected source uses math/rand, within [0, n).
func TestReconnectPolicyDrawsFromMathRand(t *testing.T) {
	p := newReconnectPolicy()
	if d := p.draw(0); d != 0 {
		t.Fatalf("draw(0) = %v", d)
	}
	for range 100 {
		if d := p.draw(time.Second); d < 0 || d >= time.Second {
			t.Fatalf("draw(1s) = %v", d)
		}
	}
}

// The agent's own wait, when no test replaces it, waits on a timer and gives
// up when the context ends.
func TestAgentSleepWaitsOnATimerUntilCancelled(t *testing.T) {
	a := newTestAgent(t, Config{})
	if !a.sleep(t.Context(), time.Millisecond) {
		t.Fatal("a 1ms wait was cut short")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if a.sleep(ctx, time.Hour) {
		t.Fatal("a wait on a cancelled context ran out")
	}
	if a.clock().IsZero() {
		t.Fatal("the agent's clock reads zero")
	}
}
