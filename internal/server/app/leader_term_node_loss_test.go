//go:build linux && dqlite

package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// nodeLossMember is an App whose leader term runs through the production
// supervisor (runLeaderController) on a real store, with the role
// observation and the database node verdict injected.
type nodeLossMember struct {
	app *App
	// stalled makes every observation wait, as an isolated leader's does,
	// until its context ends or the stall is released; otherwise, and once
	// released, it names this member.
	stalled atomic.Bool
	// node is the node verdict readyz and the supervisor read; reads
	// counts the reads: one per observation the supervisor begins and one
	// per poll while an observation is in flight.
	node  atomic.Value // cluster.NodeLeader
	reads atomic.Int64
	// inFlight receives once for each observation that starts stalled.
	inFlight     chan struct{}
	starts, ends chan time.Time
	logs         *termLog
}

// termLog is a slog destination the test reads while the supervisor
// writes.
type termLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *termLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *termLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// nodeLossLine is the line that says a term ended for the node's verdict.
const nodeLossLine = "the leader term ended: this member's database node knows no leader"

// startBound bounds a term's start for liveness only: the next observation
// comes within one interval and BeginSchedulingLeadership is one local
// write, but a loaded machine stretches both, and how long the start takes
// is not what these tests assert.
const startBound = 30 * time.Second

func newNodeLossMember(t *testing.T) *nodeLossMember {
	t.Helper()
	return newNodeLossMemberLost(t, cluster.NodeLeader{Known: true})
}

// newNodeLossMemberLost is newNodeLossMember whose node verdict starts as
// node.
func newNodeLossMemberLost(t *testing.T, node cluster.NodeLeader) *nodeLossMember {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "term.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	m := &nodeLossMember{inFlight: make(chan struct{}, 64), starts: make(chan time.Time, 8), ends: make(chan time.Time, 8), logs: &termLog{}}
	m.node.Store(node)
	st.SetLocalSchedulingLeader(func(ctx context.Context) (bool, error) {
		if !m.stalled.Load() {
			return true, nil
		}
		select {
		case m.inFlight <- struct{}{}:
		default:
		}
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for m.stalled.Load() {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-tick.C:
			}
		}
		return true, nil
	})
	st.SetDatabaseNodeLeader(func() cluster.NodeLeader {
		m.reads.Add(1)
		return m.node.Load().(cluster.NodeLeader)
	})
	m.app = &App{store: st, log: slog.New(slog.NewTextHandler(m.logs, nil))}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.app.runLeaderController(ctx, nil, func(ctx context.Context) {
			m.starts <- time.Now()
			<-ctx.Done()
			m.ends <- time.Now()
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	return m
}

func (m *nodeLossMember) waitStart(t *testing.T) {
	t.Helper()
	select {
	case <-m.starts:
	case <-time.After(startBound):
		t.Fatal("the leader term did not start")
	}
}

// waitReads waits until the node verdict has been read n more times since
// from, or limit passes; it reports whether it saw them.
func (m *nodeLossMember) waitReads(from int64, n int64, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for m.reads.Load() < from+n {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// stall makes the observations wait and returns once one is in flight.
func (m *nodeLossMember) stall(t *testing.T) {
	t.Helper()
	for len(m.inFlight) > 0 {
		<-m.inFlight
	}
	m.stalled.Store(true)
	select {
	case <-m.inFlight:
	case <-time.After(startBound):
		t.Fatal("no observation started")
	}
}

// An isolated leader's database node steps down for want of a majority's
// contact, and readyz answers no_known_leader at once (ADR 0109 decision 14).
// Its observations of the role meanwhile get no answer, and the freshness
// period tolerated them: the leader-only work went on for the freshness
// period and two observation timeouts (about 22 s at slow-storage@160ms,
// GWKS-947). The supervisor reads the same node verdict, so the term ends
// within one observation interval, even while an observation is in flight;
// it does not start again until the node knows its leader.
//
//	go test -tags dqlite,nosqlite3 -run TestAStepDownOfThisMembersNodeEndsTheLeaderTermWithinAnObservation ./internal/server/app/
func TestAStepDownOfThisMembersNodeEndsTheLeaderTermWithinAnObservation(t *testing.T) {
	interval := leaderTermTiming(cluster.ProcessStorageTier()).interval
	m := newNodeLossMember(t)
	m.waitStart(t)
	m.stall(t)
	stepped := time.Now()
	m.node.Store(cluster.NodeLeader{Since: stepped, NoMajority: true})
	// The bound is the ticket's: within one observation interval. The
	// mechanism gives one poll (nodeLossPoll, 100 ms) for the observation in
	// flight to be cut, and the term is cancelled at once after it, so the
	// bound leaves ten polls for a loaded machine. Without the verdict the
	// term ends only when an observation begun past the freshness period
	// (3 s) times out (2 s more), at least 4 s after the step-down.
	select {
	case ended := <-m.ends:
		if took := ended.Sub(stepped); took > interval {
			t.Fatalf("the term ended %v after the step-down, want within one observation interval (%v)", took, interval)
		}
	case <-time.After(startBound):
		t.Fatal("the term did not end after the step-down")
	}
	deadline := time.Now().Add(startBound)
	for m.app.inferenceRoleHeld() {
		if time.Now().After(deadline) {
			t.Fatal("the loss was not recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := strings.Count(m.logs.String(), nodeLossLine); got != 1 {
		t.Fatalf("the node's verdict is logged %d times for the term that ended, want once:\n%s", got, m.logs)
	}

	// The database answers again and names this member, but the node still
	// knows no leader: readyz says no_known_leader, so no term starts. Two
	// more observations (two reads of the verdict, an interval apart) show
	// it: a term the first one started would have recorded the role before
	// the second began.
	m.stalled.Store(false)
	if !m.waitReads(m.reads.Load(), 2, startBound) {
		t.Fatal("the supervisor stopped observing")
	}
	if m.app.inferenceRoleHeld() || len(m.starts) > 0 {
		t.Fatal("a term started while the node knows no leader")
	}
	// Liveness only: once the node knows its leader the next observation
	// starts a term.
	m.node.Store(cluster.NodeLeader{Known: true})
	m.waitStart(t)
}

// A member that never led logs nothing about a term ending, however long its
// node knows no leader (readyz logs that span), and starts no term.
func TestAMemberThatNeverLedLogsNoTermEnd(t *testing.T) {
	m := newNodeLossMemberLost(t, cluster.NodeLeader{Since: time.Now().Add(-time.Hour), NoMajority: true})
	// Three supervisor iterations, an interval apart, each reading the
	// verdict once and asking nothing.
	if !m.waitReads(0, 3, startBound) {
		t.Fatal("the supervisor did not observe")
	}
	if m.app.inferenceRoleHeld() || len(m.starts) > 0 {
		t.Fatal("a term started while the node knows no leader")
	}
	if strings.Contains(m.logs.String(), nodeLossLine) {
		t.Fatalf("a member that never led logged a term end:\n%s", m.logs)
	}
}

// The node verdict is readyz's (NodeLeader.Lost with NodeLeaderHold): a node
// with no leader for longer than the hold ends the term too; one within the
// hold, a non-voter's node and a node that knows its leader leave a stalled
// observation to the freshness period, as before.
func TestOnlyReadyzsNodeVerdictEndsTheLeaderTerm(t *testing.T) {
	interval := leaderTermTiming(cluster.ProcessStorageTier()).interval
	hold := cluster.NodeLeaderHold(cluster.ProcessStorageTier())
	for _, tc := range []struct {
		name string
		node func(now time.Time) cluster.NodeLeader
		ends bool
	}{
		{"no leader for longer than the hold", func(now time.Time) cluster.NodeLeader {
			return cluster.NodeLeader{Since: now.Add(-hold - time.Second)}
		}, true},
		{"no leader within the hold", func(now time.Time) cluster.NodeLeader { return cluster.NodeLeader{Since: now} }, false},
		{"a non-voter's node", func(now time.Time) cluster.NodeLeader {
			return cluster.NodeLeader{Since: now.Add(-time.Hour), NoMajority: true, NonVoter: true}
		}, false},
		{"a node that knows its leader", func(time.Time) cluster.NodeLeader { return cluster.NodeLeader{Known: true} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newNodeLossMember(t)
			m.waitStart(t)
			m.stall(t)
			from := m.reads.Load()
			m.node.Store(tc.node(time.Now()))
			if tc.ends {
				// As in the step-down case: one poll by the mechanism,
				// one interval by the ticket.
				select {
				case <-m.ends:
				case <-time.After(interval):
					t.Fatal("the term did not end within one observation interval")
				}
				return
			}
			// Three polls of the observation in flight read the verdict;
			// a verdict that held would have cut it at the first and
			// ended the term. Three polls (about 300 ms) stay far inside
			// the 2 s hold of the case that is within it.
			if !m.waitReads(from, 3, startBound) {
				t.Fatal("the observation in flight is not polled")
			}
			select {
			case <-m.ends:
				t.Fatal("the term ended within the freshness period")
			default:
			}
		})
	}
}

// The wrapper itself: a lost node answers "not this member" without asking,
// cuts an observation in flight within a poll and cancels it, and passes an
// answer or a failure through unchanged while the node knows its leader.
func TestNodeLossEndsTermWrapsTheObservation(t *testing.T) {
	var node atomic.Value // cluster.NodeLeader
	node.Store(cluster.NodeLeader{Known: true})
	asked := make(chan context.Context, 4)
	answer := make(chan roleObservation, 1)
	observe := nodeLossEndsTerm(func() cluster.NodeLeader { return node.Load().(cluster.NodeLeader) },
		2*time.Second, time.Now, func(ctx context.Context) (bool, error) {
			asked <- ctx
			select {
			case a := <-answer:
				return a.local, a.err
			case <-ctx.Done():
				return false, ctx.Err()
			}
		})

	answer <- roleObservation{local: true}
	if local, err := observe(t.Context()); !local || err != nil {
		t.Fatalf("answer = %v, %v; want true, nil", local, err)
	}
	<-asked
	failed := errors.New("leader connection reset")
	answer <- roleObservation{err: failed}
	if local, err := observe(t.Context()); local || !errors.Is(err, failed) {
		t.Fatalf("answer = %v, %v; want false, %v", local, err, failed)
	}
	<-asked

	// In flight: the step-down cuts it within a poll and cancels it.
	type result struct {
		local bool
		err   error
		at    time.Time
	}
	got := make(chan result, 1)
	go func() {
		local, err := observe(t.Context())
		got <- result{local, err, time.Now()}
	}()
	inFlight := <-asked
	stepped := time.Now()
	node.Store(cluster.NodeLeader{Since: stepped, NoMajority: true})
	r := <-got
	if r.local || r.err != nil {
		t.Fatalf("answer = %v, %v; want false, nil", r.local, r.err)
	}
	// One poll (100 ms) by the mechanism. Without it the observation would
	// return only at its timeout (2 s, termObservation) or, here, never; half
	// the timeout separates the two with ten polls of margin.
	if took := r.at.Sub(stepped); took > termObservation/2 {
		t.Fatalf("the observation in flight was cut %v after the step-down, want well within the observation timeout (%v)", took, termObservation/2)
	}
	select {
	case <-inFlight.Done():
	case <-time.After(time.Second):
		t.Fatal("the observation cut short was not cancelled")
	}

	// Lost before it starts: nothing is asked.
	if local, err := observe(t.Context()); local || err != nil {
		t.Fatalf("answer = %v, %v; want false, nil", local, err)
	}
	select {
	case <-asked:
		t.Fatal("a lost node still asked the database")
	default:
	}
}
