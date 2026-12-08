package conn

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// redialRecorder stands in for the data lane's wait: it records each wait
// and returns at once, so the schedule is seen without being waited out.
type redialRecorder struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (r *redialRecorder) wait(ctx context.Context, d time.Duration) bool {
	r.mu.Lock()
	r.waits = append(r.waits, d)
	r.mu.Unlock()
	return ctx.Err() == nil
}

func (r *redialRecorder) recorded() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Duration(nil), r.waits...)
}

func cutConnection(w http.ResponseWriter) {
	if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
		_ = conn.Close()
	}
}

// runDataLaneRefused runs a dual-lane connection whose first data dials the
// server refuses with answers (in order), and returns the waits between
// them once the lane is up.
func runDataLaneRefused(t *testing.T, answers ...func(http.ResponseWriter)) []time.Duration {
	t.Helper()
	s := &laneTestServer{sessionID: "sess-1"}
	var mu sync.Mutex
	next := 0
	s.refuseData = func(w http.ResponseWriter) bool {
		mu.Lock()
		defer mu.Unlock()
		if next == len(answers) {
			return false
		}
		answers[next](w)
		next++
		return true
	}
	rec := &redialRecorder{}
	c, stop := runAgainstWith(t, s, true, func(c *Conn) { c.redialWait = rec.wait })
	waitDataLane(t, c, true)
	if err := stop(); err != nil {
		t.Fatalf("Run after cancel = %v", err)
	}
	waits := rec.recorded()
	if len(waits) < len(answers) {
		t.Fatalf("%d waits for %d refusals: %v", len(waits), len(answers), waits)
	}
	return waits[:len(answers)]
}

// While the control plane refuses with a Retry-After (a member that cannot
// reach the leader, a cluster starting), the data lane comes back after it
// every time instead of backing off toward 30 s, and opens once served.
func TestDataLaneRefusedComesBackAfterRetryAfter(t *testing.T) {
	refuse := func(w http.ResponseWriter) { closedMemberAnswer(w, "leader_unreachable", "3") }
	waits := runDataLaneRefused(t, refuse, refuse, refuse, refuse, refuse)
	for i, d := range waits {
		if d < 3*time.Second || d > 4500*time.Millisecond {
			t.Fatalf("wait %d = %v, want the 3s Retry-After plus at most half; all: %v", i, d, waits)
		}
	}
}

// An older server's refusal carries the code but no Retry-After: the lane
// comes back after the 2 s a current server would have asked for.
func TestDataLaneRefusedWithoutRetryAfterWaitsTheServersDefault(t *testing.T) {
	refuse := func(w http.ResponseWriter) { closedMemberAnswer(w, "proof_expired", "") }
	waits := runDataLaneRefused(t, refuse, refuse, refuse, refuse)
	for i, d := range waits {
		if d < 2*time.Second || d > 3*time.Second {
			t.Fatalf("wait %d = %v, want 2s plus at most half; all: %v", i, d, waits)
		}
	}
}

// A refusal for a state an operator has to end keeps the backoff, even when
// the answer carries a Retry-After.
func TestDataLaneRefusedForAPersistentStateBacksOff(t *testing.T) {
	refuse := func(w http.ResponseWriter) { closedMemberAnswer(w, proto.RefusalMemberRevoked, "2") }
	waits := runDataLaneRefused(t, refuse, refuse, refuse, refuse)
	for i, d := range waits {
		full := time.Second << i
		if d < full/2 || d > full {
			t.Fatalf("wait %d = %v, want %v-%v of backoff; all: %v", i, d, full/2, full, waits)
		}
	}
}

// A refusal that says nothing about when, and a connection cut before any
// answer, keep the exponential backoff.
func TestDataLaneUnexplainedFailuresBackOff(t *testing.T) {
	bare := func(w http.ResponseWriter) { http.Error(w, "refused", http.StatusServiceUnavailable) }
	for name, answer := range map[string]func(http.ResponseWriter){"bare 503": bare, "connection cut": cutConnection} {
		t.Run(name, func(t *testing.T) {
			waits := runDataLaneRefused(t, answer, answer, answer, answer)
			// dataLaneBackoff(n) is jittered over [d/2, d] of 1s, 2s, 4s, 8s.
			for i, d := range waits {
				full := time.Second << i
				if d < full/2 || d > full {
					t.Fatalf("wait %d = %v, want %v-%v of backoff; all: %v", i, d, full/2, full, waits)
				}
			}
		})
	}
}

// A Retry-After starts the backoff again: a failure after it waits the first
// step, not the one the earlier failures had reached.
func TestDataLaneRetryAfterResetsTheBackoff(t *testing.T) {
	bare := func(w http.ResponseWriter) { http.Error(w, "refused", http.StatusServiceUnavailable) }
	later := func(w http.ResponseWriter) { closedMemberAnswer(w, "no_known_leader", "2") }
	waits := runDataLaneRefused(t, bare, bare, bare, later, bare)
	if d := waits[2]; d < 2*time.Second {
		t.Fatalf("third backoff = %v, want 2-4s; all: %v", d, waits)
	}
	if d := waits[3]; d < 2*time.Second || d > 3*time.Second {
		t.Fatalf("after the Retry-After refusal = %v, want 2-3s; all: %v", d, waits)
	}
	if d := waits[4]; d < 500*time.Millisecond || d > time.Second {
		t.Fatalf("the failure after it = %v, want the first step (0.5-1s); all: %v", d, waits)
	}
}

// The retirement's quick retries (ADR 0096) and a Retry-After do not fight:
// inside the window a 503 is retried quickly whatever it asks, since the
// window is shorter than any Retry-After; past it the Retry-After rules.
func TestDataLaneRedialDelayOrder(t *testing.T) {
	later := &connectionFailure{reason: "ws_upgrade", cause: &dataLaneDialError{status: 503, err: &RetryLaterError{Status: 503, After: 2 * time.Second, err: errors.New("503")}}}
	stale := &connectionFailure{cause: &RejectError{Reason: proto.RejectStaleSession}}
	refused := errors.New("connection refused")

	if d, attempt := dataLaneRedialDelay(later, 3, true); d < retireFastRetryBase || d > retireFastRetryBase+retireFastRetryJitter || attempt != 3 {
		t.Fatalf("in the retire window: %v, attempt %d; want a quick retry and the attempt kept", d, attempt)
	}
	if d, attempt := dataLaneRedialDelay(later, 3, false); d < 2*time.Second || d > 3*time.Second || attempt != 0 {
		t.Fatalf("past the window: %v, attempt %d; want the Retry-After and the backoff reset", d, attempt)
	}
	if d, attempt := dataLaneRedialDelay(stale, 2, true); d > retireFastRetryBase+retireFastRetryJitter || attempt != 2 {
		t.Fatalf("stale session in the window: %v, attempt %d", d, attempt)
	}
	if d, attempt := dataLaneRedialDelay(refused, 2, true); attempt != 3 || d < 2*time.Second || d > 4*time.Second {
		t.Fatalf("network error in the window: %v, attempt %d; want the third backoff step", d, attempt)
	}
}

// The data lane's own wait, when no test replaces it, waits on a timer and
// gives up when the connection's context ends.
func TestDataLaneWaitsOnATimerUntilCancelled(t *testing.T) {
	c := New(Credentials{NodeToken: "secret"}, nil, nil, capabilityProber{}, nil)
	if !c.waitRedial(t.Context(), time.Millisecond) {
		t.Fatal("a 1ms wait was cut short")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if c.waitRedial(ctx, time.Hour) {
		t.Fatal("a wait on a cancelled context ran out")
	}
}
