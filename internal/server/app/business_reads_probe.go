package app

import (
	"context"
	"errors"
	"sync"
	"time"
)

// businessReadsGap is the pause between the end of one readiness read and
// the start of the next.
const businessReadsGap = time.Second

// businessReadsVerdict is what a member's readyz says about its business
// reads (ADR 0109 decision 14).
type businessReadsVerdict int

const (
	// businessReadsReady: the last read succeeded and the one in progress,
	// if any, is younger than the bound.
	businessReadsReady businessReadsVerdict = iota
	// businessReadsLate: a read has run past the bound, now or the last
	// time; readyz answers 503 request_deadline.
	businessReadsLate
	// businessReadsFailed: the last read failed, or the generation's first
	// read has not finished; readyz answers the API's own 503.
	businessReadsFailed
)

// businessReadsProbe makes readyz's business read in the background, one at
// a time, so that answering readyz reads nothing (ADR 0109 decision 14). A
// read past bound is abandoned: the database client may return only after
// its context, so the next read starts without it, and at most one
// abandoned read is outstanding; with one, the next waits for it to return.
type businessReadsProbe struct {
	read  func(context.Context) error
	bound time.Duration
	now   func() time.Time

	mu sync.Mutex
	// finished says a read of this probe has ended, in time or not.
	finished bool
	// verdict is what the last read to end said.
	verdict businessReadsVerdict
	// started is when the read in progress began; zero with none.
	started time.Time
}

func newBusinessReadsProbe(read func(context.Context) error, bound time.Duration) *businessReadsProbe {
	return &businessReadsProbe{read: read, bound: bound, now: time.Now}
}

// state is the verdict readyz answers with now; it does no I/O.
func (p *businessReadsProbe) state() businessReadsVerdict {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.started.IsZero() && p.now().Sub(p.started) > p.bound {
		return businessReadsLate
	}
	if !p.finished {
		return businessReadsFailed
	}
	return p.verdict
}

// run reads until ctx ends.
func (p *businessReadsProbe) run(ctx context.Context) {
	var abandoned <-chan struct{}
	for ctx.Err() == nil {
		if abandoned != nil {
			select {
			case <-abandoned:
				abandoned = nil
			case <-ctx.Done():
				return
			}
		}
		if returned := p.readOnce(ctx); returned != nil {
			abandoned = returned
		}
		select {
		case <-time.After(businessReadsGap):
		case <-ctx.Done():
			return
		}
	}
}

// readOnce makes one read bounded by p.bound. It returns nil when the read
// returned in time, and otherwise the channel closed once the abandoned
// read returns.
func (p *businessReadsProbe) readOnce(ctx context.Context) <-chan struct{} {
	read, cancel := context.WithTimeout(ctx, p.bound)
	returned := make(chan struct{})
	var err error
	p.mu.Lock()
	p.started = p.now()
	p.mu.Unlock()
	go func() {
		defer close(returned)
		err = p.read(read)
	}()
	timer := time.NewTimer(p.bound)
	defer timer.Stop()
	select {
	case <-returned:
		// Read before cancel: cancelling sets the context's error.
		cut := errors.Is(read.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		cancel()
		verdict := businessReadsReady
		switch {
		case err == nil:
		case cut:
			// Cut by its own bound just as the timer was due.
			verdict = businessReadsLate
		default:
			verdict = businessReadsFailed
		}
		p.end(verdict)
		return nil
	case <-timer.C:
	case <-ctx.Done():
	}
	cancel()
	p.end(businessReadsLate)
	return returned
}

func (p *businessReadsProbe) end(verdict businessReadsVerdict) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finished, p.verdict, p.started = true, verdict, time.Time{}
}
