package app

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
)

// heldTermRuntime runs one leadership term once the test opens it, on a
// context the test cancels, and says when the term has returned.
type heldTermRuntime struct {
	*recordingRuntime
	open     chan struct{}
	termCtx  context.Context
	endTerm  context.CancelFunc
	returned chan struct{}
}

func (r *heldTermRuntime) runLeaderTerm(ctx context.Context, _ *App, run func(context.Context)) {
	select {
	case <-r.open:
	case <-ctx.Done():
		return
	}
	defer close(r.returned)
	run(r.termCtx)
}

// termEndWithin is the standard tier's drain limit.
var termEndWithin = termDrainLimitFor(storagetier.Standard)

// A leadership term ends while every connection of the database is taken, as
// on a member that lost its majority, where the pool waits for a leader that
// does not come (GWKS-784). Every leader-only worker of the term returns
// within the drain limit all the same: the store calls they make carry the
// term's context, so the term's end reaches the ones waiting for a
// connection.
func TestATermEndsWhileItsWorkersWaitForTheDatabase(t *testing.T) {
	termCtx, endTerm := context.WithCancel(context.Background())
	defer endTerm()
	rt := &heldTermRuntime{recordingRuntime: &recordingRuntime{}, open: make(chan struct{}), termCtx: termCtx, endTerm: endTerm, returned: make(chan struct{})}
	a := newMemberApp(t, rt)
	watch := watchTerms(a)
	_, cancel, done := runUntilBound(t, a)

	sqlDB, err := a.store.DB().DB()
	if err != nil {
		t.Fatal(err)
	}
	// Take the writer's one connection: every statement on it waits in the
	// pool, as on a member that lost its majority.
	held, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = held.Close()
		}
	}
	defer func() {
		release()
		cancel()
		if err := waitRun(t, done); err != nil {
			t.Error(err)
		}
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	}()
	waits := sqlDB.Stats().WaitCount
	close(rt.open)
	plan, err := a.businessWorkerPlan()
	if err != nil {
		t.Fatal(err)
	}
	names := workerNames(plan.LeaderOnly())
	deadline := time.After(20 * time.Second)
	for {
		_, started := watch.snapshot()
		all := true
		for _, name := range names {
			if started[name] == 0 {
				all = false
			}
		}
		if all && sqlDB.Stats().WaitCount > waits {
			break
		}
		select {
		case <-watch.changed:
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatalf("the term's workers did not start and wait for the database: started %v, waits %d", started, sqlDB.Stats().WaitCount-waits)
		}
	}

	endTerm()
	select {
	case <-rt.returned:
	case <-time.After(termEndWithin):
		running, _ := watch.snapshot()
		buf := make([]byte, 1<<22)
		stacks := string(buf[:runtime.Stack(buf, true)])
		var waiting []string
		for _, g := range strings.Split(stacks, "\n\n") {
			if strings.Contains(g, "database/sql.(*DB).conn") {
				waiting = append(waiting, g)
			}
		}
		release()
		t.Fatalf("workers %v still running %v after their term ended; waiting for a connection:\n%s", running, termEndWithin, strings.Join(waiting, "\n\n"))
	}
}

// On every tier the calls of an ended term end, and the worker waiting on
// one has its return margin, before the drain limit: the drain limit is
// never the final-write limit itself (ADR 0109 decision 2).
func TestATermsCallsEndWithinItsDrainLimit(t *testing.T) {
	for _, tier := range append(storagetier.All(), "slow-storage@100ms") {
		final, drain := termFinalWriteFor(tier), termDrainLimitFor(tier)
		if final+termReturnMargin > drain {
			t.Errorf("%s: the calls end %v after the term, the drain limit is %v", tier, final, drain)
		}
		// A worker let go while it looks for the leader returns after the
		// client's backoff: the margin has to leave time past it.
		if termReturnMargin <= databaseClientBackoffCap {
			t.Errorf("the return margin %v does not cover the client's backoff of %v", termReturnMargin, databaseClientBackoffCap)
		}
	}
}
