package pushstate

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store/pstate"
)

// stalledStore is the real store whose writes, once stalled, wait for the
// database as one that does not answer does: until the call's context ends.
type stalledStore struct {
	*faultyStore
	stalled  atomic.Bool
	deadline atomic.Pointer[time.Time]
	ended    atomic.Pointer[error]
}

func (s *stalledStore) WritePushedState(ctx context.Context, b *pstate.Batch) (pstate.Result, error) {
	if !s.stalled.Load() {
		return s.faultyStore.WritePushedState(ctx, b)
	}
	if d, ok := ctx.Deadline(); ok {
		s.deadline.Store(&d)
	}
	<-ctx.Done()
	err := ctx.Err()
	s.ended.Store(&err)
	return pstate.Result{}, err
}

// The writer's last commit as it stops waits for the database no longer
// than its final-write limit: a writer in a lost leadership term whose
// database does not answer still stops (ADR 0109 decision 2).
//
//	go test ./internal/server/pushstate -count=1 -run '^TestTheLastCommitWaitsNoLongerThanTheFinalWriteLimit$'
func TestTheLastCommitWaitsNoLongerThanTheFinalWriteLimit(t *testing.T) {
	const limit = 200 * time.Millisecond
	st := &stalledStore{faultyStore: openStore(t, "")}
	h := newHarness(t, st.faultyStore, newFakeClock("2026-12-08T10:00:00Z"), func(c *Config) {
		c.Store = st
		c.FinalWrite = limit
	}).load().run()
	st.stalled.Store(true)
	stopping := time.Now()
	stopped := make(chan struct{})
	go func() { defer close(stopped); h.stop() }()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the writer is still stopping 10 s after it was told to stop; its last commit waits for the database")
	}
	took := time.Since(stopping)
	d := st.deadline.Load()
	if d == nil {
		t.Fatal("the last commit ran without a deadline")
	}
	if left := d.Sub(stopping); left > limit+100*time.Millisecond {
		t.Fatalf("the last commit's deadline was %v after the stop, want at most the final-write limit %v", left, limit)
	}
	if e := st.ended.Load(); e == nil || !errors.Is(*e, context.DeadlineExceeded) {
		t.Fatalf("the stalled commit ended with %v, want the deadline", e)
	}
	if took < limit {
		t.Fatalf("the writer stopped after %v, before its final-write limit %v: the last commit was not tried", took, limit)
	}
}

// A writer given no final-write limit waits ten seconds at most.
//
//	go test ./internal/server/pushstate -count=1 -run '^TestTheFinalWriteLimitDefaultsToTenSeconds$'
func TestTheFinalWriteLimitDefaultsToTenSeconds(t *testing.T) {
	h := newHarness(t, openStore(t, ""), newFakeClock("2026-12-08T10:00:00Z"))
	if got := h.s.cfg.FinalWrite; got != 10*time.Second {
		t.Fatalf("the default final-write limit is %v, want 10s", got)
	}
}
