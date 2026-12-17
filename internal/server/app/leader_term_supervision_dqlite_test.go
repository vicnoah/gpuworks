//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
	"gpuworks.ai/gpuworks/internal/server/leaderterm"
)

// leaderWorkers is a's leader-only workers, as Run hands them to its terms.
func leaderWorkers(t *testing.T, a *App) []leaderterm.Worker {
	t.Helper()
	plan, err := a.businessWorkerPlan()
	if err != nil {
		t.Fatal(err)
	}
	return plan.LeaderOnly()
}

// waitStarted waits until every one of names has started n times.
func (w *termWatch) waitStarted(t *testing.T, names []string, n int) {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		_, started := w.snapshot()
		if !slices.ContainsFunc(names, func(name string) bool { return started[name] < n }) {
			return
		}
		select {
		case <-w.changed:
		case <-timeout:
			t.Fatalf("leader-only workers started = %v; want each of %v %d times", started, names, n)
		}
	}
}

// supervisedRuntime runs an App's leadership terms through the production
// supervisor (superviseTerms) and the production term (the run App.Run hands
// it), with the role observation injected: leader says which member leads.
// onRole records each loss after checking that no worker of the lost term is
// still running.
type supervisedRuntime struct {
	*recordingRuntime
	self    string
	leader  *atomic.Value // string
	watch   *termWatch
	losses  chan []string // the workers still running when a loss was recorded
	timing  termTiming
	observe func(context.Context) (bool, error)
}

func (r *supervisedRuntime) runLeaderTerm(ctx context.Context, a *App, run func(context.Context)) {
	observe := r.observe
	if observe == nil {
		observe = func(context.Context) (bool, error) { return r.leader.Load().(string) == r.self, nil }
	}
	superviseTerms(ctx, false, observe, run, a.log, r.timing, func(leader bool) error {
		if !leader {
			running, _ := r.watch.snapshot()
			r.losses <- running
		}
		return nil
	}, nil, nil)
}

func newSupervisedApp(t *testing.T, self string, leader *atomic.Value) (*App, *supervisedRuntime) {
	t.Helper()
	rt := &supervisedRuntime{recordingRuntime: &recordingRuntime{}, self: self, leader: leader, losses: make(chan []string, 4),
		timing: termTiming{interval: 5 * time.Millisecond, observation: time.Second, tolerance: leaderFreshness, drainLimit: termDrainLimit}}
	a := newMemberApp(t, rt)
	rt.watch = watchTerms(a)
	return a, rt
}

// When leadership moves, the production supervisor drains the old leader's
// term before it records the loss: every leader-only worker of the old term
// has returned by then. The new leader starts each of them, a member that
// does not lead starts none, and regaining leadership starts every worker
// again in a new term. Every step waits on the workers' own start and stop.
func TestALeaderChangeMovesEveryLeaderOnlyWorker(t *testing.T) {
	var leader atomic.Value
	leader.Store("")
	a, aRT := newSupervisedApp(t, "a", &leader)
	b, bRT := newSupervisedApp(t, "b", &leader)
	names := workerNames(leaderWorkers(t, a))
	_, cancelA, doneA := runUntilBound(t, a)
	_, cancelB, doneB := runUntilBound(t, b)

	leader.Store("a")
	aRT.watch.waitStarted(t, names, 1)
	if running, started := bRT.watch.snapshot(); len(running) != 0 || len(started) != 0 {
		t.Fatalf("a member that does not lead started %v", started)
	}

	leader.Store("b")
	if still := <-aRT.losses; len(still) != 0 {
		t.Fatalf("the old leader recorded its loss while %v still ran", still)
	}
	bRT.watch.waitStarted(t, names, 1)
	if running, started := aRT.watch.snapshot(); len(running) != 0 || slices.ContainsFunc(names, func(n string) bool { return started[n] != 1 }) {
		t.Fatalf("the old leader ran %v (started %v) while the new one led", running, started)
	}

	leader.Store("a")
	if still := <-bRT.losses; len(still) != 0 {
		t.Fatalf("the second leader recorded its loss while %v still ran", still)
	}
	aRT.watch.waitStarted(t, names, 2)

	cancelA()
	cancelB()
	for _, done := range []chan error{doneA, doneB} {
		if err := waitRun(t, done); err != nil {
			t.Fatal(err)
		}
	}
	if running, _ := aRT.watch.snapshot(); len(running) != 0 {
		t.Fatalf("workers still running after Run returned: %v", running)
	}
	for _, app := range []*App{a, b} {
		if err := app.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// supervise runs superviseTerms over workers with an injected observation
// and records what it is told, for the tests below.
type supervised struct {
	watch  *termWatch
	roles  chan bool
	cancel context.CancelFunc
	done   chan struct{}
}

func supervise(t *testing.T, observe func(context.Context) (bool, error), timing termTiming, workers ...leaderterm.Worker) *supervised {
	t.Helper()
	s := &supervised{roles: make(chan bool, 16), done: make(chan struct{})}
	trace := &App{}
	s.watch = watchTerms(trace)
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() {
		defer close(s.done)
		superviseTerms(ctx, false, observe, func(ctx context.Context) { leaderterm.RunTerm(ctx, workers, trace.termTrace) }, log, timing,
			func(leader bool) error { s.roles <- leader; return nil }, nil, nil)
	}()
	t.Cleanup(func() { cancel(); <-s.done })
	return s
}

func blockUntilCancelled(ctx context.Context) { <-ctx.Done() }

// role is the next role the supervisor records, failing the test when none
// comes within 10 s.
func (s *supervised) role(t *testing.T) bool {
	t.Helper()
	select {
	case leader := <-s.roles:
		return leader
	case <-time.After(10 * time.Second):
		t.Fatal("no role recorded within 10 s")
		return false
	}
}

// A worker whose last write hangs (a leader cut off from the database) does
// not hold the loss back past the drain limit: the loss is recorded within
// it, and no new term starts until that worker has returned, so one process
// never runs two terms.
func TestALostTermIsRecordedWithinTheDrainLimit(t *testing.T) {
	var leading atomic.Bool
	leading.Store(true)
	release := make(chan struct{})
	var released atomic.Bool
	free := func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	}
	stuck := leaderterm.Leader("stuck_final_write", leaderterm.Forgets("a test worker keeps nothing between terms"), func(ctx context.Context) {
		<-ctx.Done()
		<-release // the final write that does not return
	})
	const limit = 100 * time.Millisecond
	s := supervise(t, func(context.Context) (bool, error) { return leading.Load(), nil },
		termTiming{interval: 5 * time.Millisecond, observation: time.Second, drainLimit: limit},
		stuck, leaderterm.Leader("prompt", leaderterm.Forgets("a test worker keeps nothing between terms"), blockUntilCancelled))
	t.Cleanup(free) // runs before the supervisor's cleanup
	if !s.role(t) {
		t.Fatal("the term did not begin with a gain")
	}
	s.watch.waitStarted(t, []string{"stuck_final_write", "prompt"}, 1)

	leading.Store(false)
	lost := time.Now()
	if s.role(t) {
		t.Fatal("expected the loss")
	}
	if waited := time.Since(lost); waited > limit+2*time.Second {
		t.Fatalf("the loss was recorded %v after it was seen", waited)
	}
	if running, _ := s.watch.snapshot(); !slices.Equal(running, []string{"stuck_final_write"}) {
		t.Fatalf("running when the loss was recorded = %v; only the stuck worker should be", running)
	}

	// Leading again: no second term while the first one's worker runs.
	leading.Store(true)
	for range 20 {
		_, started := s.watch.snapshot()
		if started["prompt"] != 1 {
			t.Fatalf("a new term started while the old one still ran: %v", started)
		}
		select {
		case role := <-s.roles:
			t.Fatalf("role %v recorded while the old term still ran", role)
		case <-time.After(5 * time.Millisecond):
		}
	}
	free()
	if !s.role(t) {
		t.Fatal("expected the gain once the old term returned")
	}
	s.watch.waitStarted(t, []string{"stuck_final_write", "prompt"}, 2)
}

// An observation that gets no answer does not end the term while the last
// one that named this member is fresh: the leader-only workers keep running.
// An answer naming another member ends it at once, and so do failures that
// outlast the tolerance.
func TestAFailedObservationKeepsTheTermWhileTheRoleIsFresh(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tolerance time.Duration
		then      func(*atomic.Int32)
		ends      bool
	}{
		{"failures within the tolerance", time.Hour, func(state *atomic.Int32) { state.Store(1) }, false},
		{"another member named", time.Hour, func(state *atomic.Int32) { state.Store(2) }, true},
		{"failures past the tolerance", 50 * time.Millisecond, func(state *atomic.Int32) { state.Store(1) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var state atomic.Int32 // 0 leads, 1 no answer, 2 another member leads
			var failures atomic.Int32
			observe := func(context.Context) (bool, error) {
				switch state.Load() {
				case 1:
					failures.Add(1)
					return true, errors.New("leader lookup unavailable")
				case 2:
					return false, nil
				}
				return true, nil
			}
			s := supervise(t, observe, termTiming{interval: 5 * time.Millisecond, observation: time.Second, tolerance: tc.tolerance}, leaderterm.Leader("w", leaderterm.Forgets("a test worker keeps nothing between terms"), blockUntilCancelled))
			s.role(t)
			s.watch.waitStarted(t, []string{"w"}, 1)
			tc.then(&state)
			if tc.ends {
				if s.role(t) {
					t.Fatal("expected the loss")
				}
				return
			}
			for failures.Load() < 20 {
				select {
				case role := <-s.roles:
					t.Fatalf("role %v recorded after a failed observation within the tolerance", role)
				case <-time.After(5 * time.Millisecond):
				}
			}
			if running, started := s.watch.snapshot(); !slices.Equal(running, []string{"w"}) || started["w"] != 1 {
				t.Fatalf("after %d failed observations: running %v started %v", failures.Load(), running, started)
			}
		})
	}
}

// productionTiming is the supervision's timing in runLeaderController.
var productionTiming = leaderTermTiming(storagetier.Standard)

// The supervision's timings follow the storage tier: unchanged on standard
// and at slow-storage's own latency, and stretched in proportion on a tier
// run at a slower latency (ADR 0109 decision 2's end, the factor decision 10
// uses for the proof's retry interval).
func TestTheLeaderTermTimingFollowsTheTier(t *testing.T) {
	standard := termTiming{interval: time.Second, observation: 2 * time.Second, tolerance: 3 * time.Second, drainLimit: 5 * time.Second}
	for _, tc := range []struct {
		tier storagetier.Tier
		want termTiming
	}{
		{storagetier.Standard, standard},
		// The final-write limit (5 s) and the return margin (2 s).
		{storagetier.SlowStorage, termTiming{interval: time.Second, observation: 2 * time.Second, tolerance: 3 * time.Second, drainLimit: 7 * time.Second}},
		{"slow-storage@100ms", termTiming{interval: time.Second, observation: 4 * time.Second, tolerance: 6 * time.Second, drainLimit: 10 * time.Second}},
	} {
		if got := leaderTermTiming(tc.tier); got != tc.want {
			t.Errorf("%s: timing = %+v, want %+v", tc.tier, got, tc.want)
		}
	}
}

// stallingObservation answers that this member leads, except that each of
// the next stalls observations blocks until its timeout, as during a storage
// stall.
type stallingObservation struct{ stalls, stalled atomic.Int32 }

func (o *stallingObservation) observe(ctx context.Context) (bool, error) {
	for {
		n := o.stalls.Load()
		if n <= 0 {
			return true, nil
		}
		if o.stalls.CompareAndSwap(n, n-1) {
			<-ctx.Done()
			o.stalled.Add(1)
			return false, ctx.Err()
		}
	}
}

// With the production timing, one observation that runs to its 2 s timeout
// keeps the term: it began within the freshness period of the last one that
// named this member. Two in a row end it, since the second began past it.
func TestOneTimedOutObservationKeepsTheTerm(t *testing.T) {
	for _, tc := range []struct {
		stalls int32
		ends   bool
	}{{1, false}, {2, true}} {
		t.Run(map[bool]string{false: "one timeout", true: "two timeouts"}[tc.ends], func(t *testing.T) {
			obs := &stallingObservation{}
			s := supervise(t, obs.observe, productionTiming, leaderterm.Leader("w", leaderterm.Forgets("a test worker keeps nothing between terms"), blockUntilCancelled))
			if !s.role(t) {
				t.Fatal("no gain")
			}
			s.watch.waitStarted(t, []string{"w"}, 1)
			obs.stalls.Store(tc.stalls)
			// The stalls take 2 s each and the observations that follow 1 s
			// apart; 3 s after the last stall the outcome has been decided.
			deadline := time.After(time.Duration(tc.stalls)*3*time.Second + 3*time.Second)
			for {
				select {
				case role := <-s.roles:
					if !tc.ends {
						t.Fatalf("one timed-out observation ended the term (role %v)", role)
					}
					if role || obs.stalled.Load() != 2 {
						t.Fatalf("role %v after %d stalled observations", role, obs.stalled.Load())
					}
					return
				case <-deadline:
					if tc.ends {
						t.Fatal("two timed-out observations in a row did not end the term")
					}
					if running, started := s.watch.snapshot(); obs.stalled.Load() != 1 || len(running) != 1 || started["w"] != 1 {
						t.Fatalf("after one stalled observation: stalled %d running %v started %v", obs.stalled.Load(), running, started)
					}
					return
				}
			}
		})
	}
}

// An answer that names another member, (false, nil), ends the term on the
// observation that gives it, with no freshness tolerance: a caller that must
// stop leading at once (the proof grace window holding the role) answers
// that way. With the production timing the loss is recorded well within the
// freshness period of the last observation that named this member.
func TestAnAnswerNamingAnotherMemberEndsTheTermAtOnce(t *testing.T) {
	var held atomic.Bool
	observe := func(context.Context) (bool, error) { return !held.Load(), nil }
	s := supervise(t, observe, productionTiming, leaderterm.Leader("w", leaderterm.Forgets("a test worker keeps nothing between terms"), blockUntilCancelled))
	if !s.role(t) {
		t.Fatal("no gain")
	}
	s.watch.waitStarted(t, []string{"w"}, 1)
	held.Store(true)
	asked := time.Now()
	if s.role(t) {
		t.Fatal("expected the loss")
	}
	if waited := time.Since(asked); waited >= leaderFreshness {
		t.Fatalf("the loss took %v, as long as the freshness period", waited)
	}
	if running, _ := s.watch.snapshot(); len(running) != 0 {
		t.Fatalf("still running when the loss was recorded: %v", running)
	}
}
