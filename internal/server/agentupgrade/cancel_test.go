package agentupgrade

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

// claimedSince is how many of the batch's nodes left the queue for a slot.
func (f *fixture) claimedSince(t *testing.T, runID uint) int {
	t.Helper()
	n := 0
	for _, p := range f.phases(t, runID) {
		if p != "queued" && p != "succeeded" && p != "skipped" {
			n++
		}
	}
	return n
}

// A pass whose context has ended — leadership lost, the server stopping —
// claims nothing more (ADR 0090 decision 10): the free slots are the next
// leader's to hand out, and no node is sent an upgrade on a context that
// can only fail it into server_stopped and then an unknown outcome, which
// would pause the batch.
func TestACancelledPassClaimsNothing(t *testing.T) {
	f := newSlotsFixture(t, 5, true, 4)
	r := f.create(t, "five", nil, 0)
	f.firstNodeConfirmed(t, r.Record.ID, "n1")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.s.reconcile(ctx); err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	f.s.attempts.wait()
	if got := f.claimedSince(t, r.Record.ID); got != 0 {
		t.Fatalf("a cancelled pass claimed %d node(s): %v", got, f.phases(t, r.Record.ID))
	}
	if f.tr.count() != 1 {
		t.Fatalf("calls = %v; want only the first node's push", f.tr.callList())
	}
	// The next leader hands the slots out on a live context.
	next, err := f.restart(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := next.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.inFlight(t, r.Record.ID); got != "n2,n3,n4,n5" {
		t.Fatalf("in flight = %q; want the next leader to take the four slots", got)
	}
	for _, uuid := range []string{"n2", "n3", "n4", "n5"} {
		if i := f.item(t, r.Record.ID, uuid); i.Reason == "server_stopped" {
			t.Fatalf("%s = %+v; nothing may be sent on the ended context", uuid, i)
		}
	}
}

// A context that ends in the middle of a pass stops it at the next claim:
// none after the cancel is claimed, and one claimed just before it goes back
// to the queue before it is sent anything.
func TestACancelMidPassStopsAtTheNextClaim(t *testing.T) {
	f := newSlotsFixture(t, 5, true, 4)
	r := f.create(t, "five", nil, 0)
	f.firstNodeConfirmed(t, r.Record.ID, "n1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The cancel lands as n2's claim commits, between the first claim and the
	// second, so n2's attempt starts on an ended context. Cancelling when the
	// pass reads n3 instead left n2's attempt racing it: it could send n2's
	// upgrade first, which is right then, and fail the test. Only a claim
	// sets the phase to transferring; observing n1 earlier in the pass names
	// that phase only in its condition.
	claims := 0
	if err := f.st.DB().Callback().Update().After("gorm:update").Register("test:cancel-after-first-claim", func(tx *gorm.DB) {
		if values, ok := tx.Statement.Dest.(map[string]any); ok && values["phase"] == "transferring" && tx.RowsAffected == 1 {
			claims++
			cancel()
		}
	}); err != nil {
		t.Fatal(err)
	}
	// The pass does not even judge a node after the cancel: judging reads
	// its connection first, and could skip it on the ended context.
	var mu sync.Mutex
	var readAfter []string
	f.tr.mu.Lock()
	f.tr.onConnection = func(uuid string) {
		if ctx.Err() != nil {
			mu.Lock()
			readAfter = append(readAfter, uuid)
			mu.Unlock()
		}
	}
	f.tr.mu.Unlock()
	if err := f.s.reconcile(ctx); err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	f.s.attempts.wait()
	if claims != 1 {
		t.Fatalf("claims = %d; want the pass to claim n2 and nothing after the cancel", claims)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(readAfter) != 0 {
		t.Fatalf("connections read after the cancel = %v; want the pass to stop before judging the next node", readAfter)
	}
	// n2, claimed before the cancel, is returned to the queue before it is
	// sent anything; the nodes after the cancel are never claimed.
	if p := f.phases(t, r.Record.ID); p["n2"] != "queued" || p["n3"] != "queued" || p["n4"] != "queued" || p["n5"] != "queued" {
		t.Fatalf("phases = %v; want every node back in, or left in, the queue", p)
	}
	if f.tr.count() != 1 {
		t.Fatalf("calls = %v; want only the first node's push", f.tr.callList())
	}
}

// A context that ends while a node is judged, after the pass's own check for
// it, still claims nothing: the claim checks the context again. n2, claimed
// before, may or may not have been sent by then; that is the test above.
func TestACancelWhileANodeIsJudgedClaimsNothing(t *testing.T) {
	f := newSlotsFixture(t, 5, true, 4)
	r := f.create(t, "five", nil, 0)
	f.firstNodeConfirmed(t, r.Record.ID, "n1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Claims run on the pass's goroutine, as does the cancel below.
	claimsAfter := 0
	if err := f.st.DB().Callback().Update().After("gorm:update").Register("test:claims-after-cancel", func(tx *gorm.DB) {
		if values, ok := tx.Statement.Dest.(map[string]any); ok && values["phase"] == "transferring" && tx.RowsAffected == 1 && ctx.Err() != nil {
			claimsAfter++
		}
	}); err != nil {
		t.Fatal(err)
	}
	f.tr.mu.Lock()
	f.tr.onConnection = func(uuid string) {
		if uuid == "n3" {
			cancel()
		}
	}
	f.tr.mu.Unlock()
	if err := f.s.reconcile(ctx); err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	f.s.attempts.wait()
	if claimsAfter != 0 {
		t.Fatalf("claims after the cancel = %d; want none", claimsAfter)
	}
	if p := f.phases(t, r.Record.ID); p["n3"] != "queued" || p["n4"] != "queued" || p["n5"] != "queued" {
		t.Fatalf("phases = %v; want n3, n4 and n5 left in the queue", p)
	}
}

// A drain whose context ends is not dispatched, even when the node has no
// request left the moment it looks: it stays draining for the next leader's
// recovery to requeue, and nothing is sent.
func TestACancelledDrainIsNotDispatched(t *testing.T) {
	f := drainFixture(t)
	r := f.create(t, "one", []string{"n1"}, 0)
	ctx, cancel := context.WithCancel(context.Background())
	f.gw.mu.Lock()
	f.gw.inflight = func([]string) int {
		cancel()
		return 0
	}
	f.gw.mu.Unlock()
	if err := f.s.reconcile(ctx); err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	f.s.attempts.wait()
	if i := f.item(t, r.Record.ID, "n1"); i.Phase != "draining" {
		t.Fatalf("n1 = %+v; want it left draining for recovery", i)
	}
	if f.tr.count() != 0 || f.gw.avoiding() != 0 {
		t.Fatalf("calls = %v avoiding = %d; want nothing sent and the preference dropped", f.tr.callList(), f.gw.avoiding())
	}
	if _, err := f.restart(f.cfg); err != nil {
		t.Fatal(err)
	}
	if i := f.item(t, r.Record.ID, "n1"); i.Phase != "queued" || i.StartedAt != nil {
		t.Fatalf("n1 after recovery = %+v; want it queued and unclaimed", i)
	}
}

// The reviewer's probe: the context ends right after the claim's UPDATE has
// committed, before anything is sent. The node goes back to the queue,
// unclaimed, rather than into server_stopped and an unknown outcome: nothing
// was sent to it (ADR 0090 decision 10).
func TestAContextEndedJustAfterTheClaimSendsNothing(t *testing.T) {
	f := newSlotsFixture(t, 1, true, 3)
	r := f.create(t, "one", nil, 0)
	// A push on an ended context fails, as the hub's stream does.
	f.tr.mu.Lock()
	f.tr.push = func(ctx context.Context) error { return ctx.Err() }
	f.tr.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := f.st.DB().Callback().Update().After("gorm:update").Register("test:cancel-after-claim", func(tx *gorm.DB) {
		for _, v := range tx.Statement.Vars {
			if v == "transferring" {
				cancel()
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.reconcile(ctx); err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	f.s.attempts.wait()
	i := f.item(t, r.Record.ID, "n1")
	if i.Phase != "queued" || i.StartedAt != nil || i.DeadlineAt != nil || i.BaselineSessionID != "" || i.Reason != "" {
		t.Fatalf("n1 = %+v; want it back in the queue, unclaimed, not server_stopped", i)
	}
	if f.tr.count() != 0 {
		t.Fatalf("calls = %v; nothing may be sent on the ended context", f.tr.callList())
	}
}

// A Run whose context ends in the middle of a pass is losing its leadership
// or stopping: the pass's context error is not a failure to report.
func TestARunEndingMidPassLogsNoFailure(t *testing.T) {
	f := newSlotsFixture(t, 3, true, 3)
	var logged bytes.Buffer
	f.s.cfg.Logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
	r := f.create(t, "three", nil, 0)
	f.firstNodeConfirmed(t, r.Record.ID, "n1")
	ctx, cancel := context.WithCancel(context.Background())
	f.tr.mu.Lock()
	f.tr.onConnection = func(uuid string) {
		if uuid == "n2" {
			cancel()
		}
	}
	f.tr.mu.Unlock()
	done := make(chan struct{})
	go func() { defer close(done); f.s.Run(ctx) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
	if strings.Contains(logged.String(), "reconcile failed") {
		t.Fatalf("an ended context was logged as a failure:\n%s", logged.String())
	}
}
