package leaderterm

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func noop(context.Context) {}

func TestNewPlanSplitsByPlacementInOrder(t *testing.T) {
	p, err := NewPlan(
		Leader("a", noop),
		Every("b", "reads this member's own files", noop),
		Leader("c", noop),
	)
	if err != nil {
		t.Fatal(err)
	}
	names := func(ws []Worker) string {
		var out []string
		for _, w := range ws {
			out = append(out, w.Name)
		}
		return strings.Join(out, ",")
	}
	if got := names(p.LeaderOnly()); got != "a,c" {
		t.Fatalf("leader-only = %s", got)
	}
	if got := names(p.EveryMember()); got != "b" {
		t.Fatalf("every member = %s", got)
	}
}

// A worker without a placement, a reason where one is needed, a name or a
// Run is refused, and so is a name used twice: registration is where a
// worker's placement is decided.
func TestNewPlanRefusesAnUnplacedOrUnexplainedWorker(t *testing.T) {
	for _, tc := range []struct {
		name    string
		workers []Worker
		want    string
	}{
		{"zero placement", []Worker{{Name: "x", Run: noop}}, "worker x has no placement"},
		{"unknown placement", []Worker{{Name: "x", Placement: Placement(9), Run: noop}}, "worker x has no placement"},
		{"every member without reason", []Worker{Every("x", " ", noop)}, "worker x runs on every member without saying why"},
		{"leader with reason", []Worker{{Name: "x", Placement: LeaderOnly, Reason: "why", Run: noop}}, "worker x runs only on the leader and needs no reason"},
		{"no name", []Worker{Leader("", noop)}, "worker 0 has no name"},
		{"no run", []Worker{Leader("x", nil)}, "worker x has no Run"},
		{"twice", []Worker{Leader("x", noop), Every("x", "r", noop)}, "worker x is registered twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewPlan(tc.workers...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v; want %q", err, tc.want)
			}
			if len(p.LeaderOnly())+len(p.EveryMember()) != 0 {
				t.Fatalf("a refused plan carries workers: %+v", p)
			}
		})
	}
}

func TestPlacementString(t *testing.T) {
	if LeaderOnly.String() != "leader_only" || EveryMember.String() != "every_member" || unplaced.String() != "unplaced(0)" {
		t.Fatal(LeaderOnly.String(), EveryMember.String(), unplaced.String())
	}
}

// traceLog records a term's starts and stops and lets a test wait for one.
type traceLog struct {
	mu      sync.Mutex
	running map[string]bool
	changed chan struct{}
}

func newTraceLog() *traceLog {
	return &traceLog{running: map[string]bool{}, changed: make(chan struct{}, 64)}
}

func (l *traceLog) trace(name string, running bool) {
	l.mu.Lock()
	l.running[name] = running
	l.mu.Unlock()
	l.changed <- struct{}{}
}

func (l *traceLog) wait(t *testing.T, ok func(map[string]bool) bool) {
	t.Helper()
	for {
		l.mu.Lock()
		done := ok(l.running)
		l.mu.Unlock()
		if done {
			return
		}
		select {
		case <-l.changed:
		case <-time.After(10 * time.Second):
			t.Fatal("trace did not reach the expected state")
		}
	}
}

// A term starts every worker on the term's context and returns only once
// every one has returned, including one that takes a while to stop.
func TestRunTermStartsEveryWorkerAndWaitsForAllToReturn(t *testing.T) {
	log := newTraceLog()
	release := make(chan struct{})
	stopped := make(chan struct{})
	slow := func(ctx context.Context) {
		<-ctx.Done()
		<-release
		close(stopped)
	}
	block := func(ctx context.Context) { <-ctx.Done() }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunTerm(ctx, []Worker{Leader("slow", slow), Leader("block", block)}, log.trace)
	}()
	log.wait(t, func(r map[string]bool) bool { return r["slow"] && r["block"] })
	cancel()
	log.wait(t, func(r map[string]bool) bool { return !r["block"] })
	select {
	case <-done:
		t.Fatal("the term returned while a worker was still stopping")
	default:
	}
	close(release)
	<-done
	<-stopped
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.running["slow"] || log.running["block"] {
		t.Fatalf("running after the term = %v", log.running)
	}
}

// Two terms run on fresh contexts: the second starts its workers again and
// the first one's workers are gone before it does.
func TestRunTermTwiceRunsEachTermFresh(t *testing.T) {
	var mu sync.Mutex
	starts := 0
	inTerm := 0
	maxInTerm := 0
	w := Leader("w", func(ctx context.Context) {
		mu.Lock()
		starts++
		inTerm++
		maxInTerm = max(maxInTerm, inTerm)
		mu.Unlock()
		<-ctx.Done()
		mu.Lock()
		inTerm--
		mu.Unlock()
	})
	for range 2 {
		log := newTraceLog()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); RunTerm(ctx, []Worker{w}, log.trace) }()
		log.wait(t, func(r map[string]bool) bool { return r["w"] })
		cancel()
		<-done
	}
	if starts != 2 || maxInTerm != 1 || inTerm != 0 {
		t.Fatalf("starts=%d max=%d left=%d", starts, maxInTerm, inTerm)
	}
}

func TestRunTermWithoutWorkersOrTraceReturns(t *testing.T) {
	RunTerm(t.Context(), nil, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	RunTerm(ctx, []Worker{Leader("w", func(ctx context.Context) { <-ctx.Done() })}, nil)
}
