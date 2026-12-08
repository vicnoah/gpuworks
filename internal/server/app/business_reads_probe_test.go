package app

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// waitReadsVerdict waits until the probe answers want, the state readyz reads.
func waitReadsVerdict(t *testing.T, p *businessReadsProbe, want businessReadsVerdict) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); p.state() != want; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("verdict %d, want %d", p.state(), want)
		}
	}
}

// finishedOnce reports whether a read has finished.
func (p *businessReadsProbe) finishedOnce() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.finished
}

// readyz's business read runs in the background (ADR 0109 decision 14):
// answering reads only its verdict, a read that fails answers the API's own
// 503, and a read past its bound answers request_deadline at once whether or
// not the database client has returned.
func TestBusinessReadsProbe(t *testing.T) {
	t.Run("not ready before the first read ends, ready after it", func(t *testing.T) {
		release := make(chan struct{})
		p := newBusinessReadsProbe(func(ctx context.Context) error { <-release; return nil }, time.Hour)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); p.run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		if got := p.state(); got != businessReadsFailed {
			t.Fatalf("verdict before the first read %d", got)
		}
		close(release)
		waitReadsVerdict(t, p, businessReadsReady)
	})
	t.Run("a failed read answers without a code, and the next success restores", func(t *testing.T) {
		var fail atomic.Bool
		fail.Store(true)
		p := newBusinessReadsProbe(func(ctx context.Context) error {
			if fail.Load() {
				return errors.New("no such table: settings")
			}
			return nil
		}, time.Hour)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); p.run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		// A read that returns its error inside the bound has finished: it
		// is failed, not late, and stays so while reads keep failing.
		for p.state() != businessReadsFailed || !p.finishedOnce() {
			time.Sleep(time.Millisecond)
		}
		for range 3 {
			if got := p.state(); got != businessReadsFailed {
				t.Fatalf("verdict after a failed read %d", got)
			}
			time.Sleep(businessReadsGap / 2)
		}
		fail.Store(false)
		waitReadsVerdict(t, p, businessReadsReady)
	})
	t.Run("a read past its bound is late at once, and at most one is left behind", func(t *testing.T) {
		const bound = 50 * time.Millisecond
		var calls, running, most atomic.Int32
		hang := make(chan struct{})
		p := newBusinessReadsProbe(func(ctx context.Context) error {
			calls.Add(1)
			now := running.Add(1)
			defer running.Add(-1)
			for {
				if seen := most.Load(); now <= seen || most.CompareAndSwap(seen, now) {
					break
				}
			}
			// A client that does not return with its context.
			<-hang
			return ctx.Err()
		}, bound)
		var at atomic.Int64
		base := time.Now()
		p.now = func() time.Time { return base.Add(time.Duration(at.Load())) }
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); p.run(ctx) }()
		for calls.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		// The read in progress has not reached its bound on readyz's clock.
		if got := p.state(); got != businessReadsFailed {
			t.Fatalf("verdict of a young first read %d", got)
		}
		at.Store(int64(bound + time.Millisecond))
		if got := p.state(); got != businessReadsLate {
			t.Fatalf("verdict of a read past its bound %d", got)
		}
		// Abandoned, it stays late; the next read waits for it.
		waitReadsVerdict(t, p, businessReadsLate)
		time.Sleep(businessReadsGap + 3*bound)
		if calls.Load() != 1 || most.Load() != 1 {
			t.Fatalf("calls %d, at most %d at once, with one read abandoned", calls.Load(), most.Load())
		}
		close(hang)
		for calls.Load() < 2 {
			time.Sleep(time.Millisecond)
		}
		cancel()
		<-done
	})
	t.Run("a read cut by its own bound counts as late", func(t *testing.T) {
		p := newBusinessReadsProbe(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, 20*time.Millisecond)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); p.run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		waitReadsVerdict(t, p, businessReadsLate)
	})
}
