// Package leaderterm places a server's background workers among the members
// of a control-plane cluster and runs the leader-only ones for one leadership
// term (ADR 0109 decision 2, the worker placement amendment).
//
// Every worker is registered with a placement. A worker placed on the leader
// runs only while this member leads scheduling: it starts when a term begins
// and is cancelled and waited for when the term ends, so the next term starts
// it again on fresh state. A worker placed on every member runs for the whole
// business generation, and its registration says why it must run there. The
// zero Placement is refused, so a new worker cannot fall to every member by
// omission.
//
// The package knows nothing of how leadership is observed: the caller hands
// RunTerm to whatever starts and ends its terms (today the controller
// supervision; later the leadership handler of ADR 0109's member state
// owner).
package leaderterm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Placement is where a worker runs among the members of a cluster. A single
// server is the leader of its own cluster of one.
type Placement uint8

const (
	// unplaced is the zero value, refused by NewPlan.
	unplaced Placement = iota
	// LeaderOnly runs the worker only during this member's leadership terms.
	LeaderOnly
	// EveryMember runs the worker on every member for its whole business
	// generation.
	EveryMember
)

func (p Placement) String() string {
	switch p {
	case LeaderOnly:
		return "leader_only"
	case EveryMember:
		return "every_member"
	default:
		return fmt.Sprintf("unplaced(%d)", uint8(p))
	}
}

// Worker is one registered background loop. Run returns once ctx ends.
type Worker struct {
	Name      string
	Placement Placement
	// Reason says why a worker placed on every member must run there; it is
	// required for EveryMember and empty for LeaderOnly.
	Reason string
	Run    func(ctx context.Context)
}

// Leader is a worker that runs only while this member leads.
func Leader(name string, run func(context.Context)) Worker {
	return Worker{Name: name, Placement: LeaderOnly, Run: run}
}

// Every is a worker that runs on every member, for the reason given.
func Every(name, reason string, run func(context.Context)) Worker {
	return Worker{Name: name, Placement: EveryMember, Reason: reason, Run: run}
}

// Plan is a validated set of workers split by placement, in registration
// order.
type Plan struct {
	leader, every []Worker
}

// NewPlan validates workers: each has a unique non-empty name, a Run, a
// placement, and a reason exactly when it runs on every member.
func NewPlan(workers ...Worker) (Plan, error) {
	var p Plan
	var errs []error
	seen := map[string]bool{}
	for i, w := range workers {
		name := strings.TrimSpace(w.Name)
		switch {
		case name == "":
			errs = append(errs, fmt.Errorf("worker %d has no name", i))
			continue
		case seen[name]:
			errs = append(errs, fmt.Errorf("worker %s is registered twice", name))
			continue
		case w.Run == nil:
			errs = append(errs, fmt.Errorf("worker %s has no Run", name))
			continue
		}
		seen[name] = true
		switch w.Placement {
		case LeaderOnly:
			if strings.TrimSpace(w.Reason) != "" {
				errs = append(errs, fmt.Errorf("worker %s runs only on the leader and needs no reason", name))
				continue
			}
			p.leader = append(p.leader, w)
		case EveryMember:
			if strings.TrimSpace(w.Reason) == "" {
				errs = append(errs, fmt.Errorf("worker %s runs on every member without saying why", name))
				continue
			}
			p.every = append(p.every, w)
		default:
			errs = append(errs, fmt.Errorf("worker %s has no placement", name))
		}
	}
	if len(errs) > 0 {
		return Plan{}, errors.Join(errs...)
	}
	return p, nil
}

// LeaderOnly are the workers a leadership term runs.
func (p Plan) LeaderOnly() []Worker { return p.leader }

// EveryMember are the workers that run for the whole generation.
func (p Plan) EveryMember() []Worker { return p.every }

// Trace is told when a worker of a term starts and after it has returned. It
// is called from the worker's own goroutine; nil traces nothing.
type Trace func(name string, running bool)

// RunTerm runs one leadership term: every worker on its own goroutine, on
// ctx. It returns once every worker has returned, so a caller that cancels
// ctx and waits for RunTerm knows no worker of the term is still running when
// the next term, or the member's follower life, begins.
func RunTerm(ctx context.Context, workers []Worker, trace Trace) {
	var wg sync.WaitGroup
	for _, w := range workers {
		wg.Go(func() {
			if trace != nil {
				trace(w.Name, true)
				defer trace(w.Name, false)
			}
			w.Run(ctx)
		})
	}
	wg.Wait()
}

// Current names the term a member runs now, for what its workers call
// without handing it the term's context: the store view each leader-only
// worker is built on (store.WithTermContext) reads Context, so the calls a
// worker makes with no context of their own end with its term (GWKS-784).
// The zero Current names no term and gives no grace.
type Current struct {
	// Grace is how long after its term ends a call made on Context may still
	// run: the term's final-write limit, so the writes a worker makes as it
	// stops land while the database answers, and a worker whose database
	// does not answer still returns within it. Zero ends them with the term.
	Grace time.Duration
	calls atomic.Pointer[context.Context]
}

// Context is the context of the calls of the term running now, nil between
// terms: it has the term's values and ends Grace after the term does. A term
// that has ended but whose workers have not all returned is still the one
// running.
func (c *Current) Context() context.Context {
	if calls := c.calls.Load(); calls != nil {
		return *calls
	}
	return nil
}

// RunTerm is RunTerm with c naming ctx's term until every worker has
// returned.
func (c *Current) RunTerm(ctx context.Context, workers []Worker, trace Trace) {
	calls, end := context.WithCancel(context.WithoutCancel(ctx))
	defer end()
	grace := c.Grace
	stopWatch := context.AfterFunc(ctx, func() {
		if grace <= 0 {
			end()
			return
		}
		time.AfterFunc(grace, end)
	})
	defer stopWatch()
	held := &calls
	c.calls.Store(held)
	defer c.calls.CompareAndSwap(held, nil)
	RunTerm(ctx, workers, trace)
}
