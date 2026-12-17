package pushstate

import (
	"context"
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// opsHolds with node 7 held as well: what acme_ops pushes at its second
// generation, leaving the entries of nodes 12 and 9 as they were.
const opsHoldsMore = `{"nodes":{"12":{"code":"ACME_MAINTENANCE","params":{"ticket":"OPS-118"}},"7":{"code":"ACME_QUARANTINE"},"9":{"code":"ACME_QUARANTINE"}}}`

// A member's business generation reads pushed state once, and its later
// leadership terms read it again before they run (GWKS-1005): member B
// loaded while member A led, A then pushed a newer table, withdrew one
// override and made another, and B's term enforces what A committed, not
// the snapshot of B's own start. The handshake hands a plugin the newer
// generation, so its next push is not refused as stale.
//
//	go test ./internal/server/pushstate -count=1 -run '^TestATermReadsBackWhatAnEarlierLeaderCommitted$'
func TestATermReadsBackWhatAnEarlierLeaderCommitted(t *testing.T) {
	ctx := context.Background()
	dsn := durableDSN(t)
	clk := newFakeClock("2026-12-01T00:00:00Z")
	ops := pusherOf(acmeOps, "push:node_holds")

	a := newHarness(t, openStore(t, dsn), clk).load().run()
	a.push(ops, extapi.KindNodeHolds, 1, opsHolds)
	withdrawn, err := a.s.Override(ctx, OverrideRequest{Owner: "acme_ops", Kind: extapi.KindNodeHolds, Entry: "9", Action: OverrideDelete, Reason: "r", ByUser: 1})
	if err != nil {
		t.Fatal(err)
	}

	// B's business generation starts while A leads.
	b := newHarness(t, openStore(t, dsn), clk).load()

	a.push(ops, extapi.KindNodeHolds, 2, opsHoldsMore)
	if _, err := a.s.RemoveOverride(ctx, withdrawn.ID); err != nil {
		t.Fatal(err)
	}
	kept, err := a.s.Override(ctx, OverrideRequest{Owner: "acme_ops", Kind: extapi.KindNodeHolds, Entry: "12", Action: OverrideDelete, Reason: "r", ByUser: 1})
	if err != nil {
		t.Fatal(err)
	}
	a.stop()

	// B leads.
	b.run()
	b.waitFor("the term to read back the newer generation", func() bool {
		held := b.s.Held("acme_ops")
		return len(held) == 1 && held[0].Generation == 2
	})
	if !b.s.Hold(7, 8).held() {
		t.Fatal("node 7, held by the newer generation, is not held")
	}
	if !b.s.Hold(9, 8).held() {
		t.Fatal("node 9 is released by an override that was withdrawn")
	}
	if b.s.Hold(12, 8).held() {
		t.Fatal("node 12 is held though an override in force releases it")
	}
	if got := b.s.Overrides(); len(got) != 1 || got[0].ID != kept.ID {
		t.Fatalf("overrides in force = %+v, want only %d", got, kept.ID)
	}
	if _, w := b.try(ops, extapi.KindNodeHolds, 2, opsHoldsMore); w == nil || w.Code != messages.ErrorPluginStateStale {
		t.Fatalf("a push at the held generation = %+v, want %s", w, messages.ErrorPluginStateStale)
	}
	b.push(ops, extapi.KindNodeHolds, 3, opsHolds)
}

// Loading pushed state writes nothing: every member loads it when its
// business generation starts, and only the leader's term writes the
// replicated database (GWKS-1005).
//
//	go test ./internal/server/pushstate -count=1 -run '^TestLoadWritesNothing$'
func TestLoadWritesNothing(t *testing.T) {
	dsn := durableDSN(t)
	clk := newFakeClock("2026-12-01T00:00:00Z")
	a := newHarness(t, openStore(t, dsn), clk).load().run()
	a.push(pusherOf(acmeAuthority), extapi.KindAvailability, 1, backupFull)
	a.stop()

	st := openStore(t, dsn)
	before, err := st.LoadPushedState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	newHarness(t, st, clk).load()
	if n := st.writes.Load(); n != 0 {
		t.Fatalf("load made %d writes", n)
	}
	after, err := st.LoadPushedState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Down) != len(before.Down) || len(after.Markers) != len(before.Markers) {
		t.Fatalf("load changed the stored state: down %+v -> %+v", before.Down, after.Down)
	}
}

// A term another process's term superseded commits nothing more (GWKS-914):
// the push it was handed and the override it was asked for are refused with
// a code that tells the plugin and the administrator to try again, and
// nothing of them is stored.
//
//	go test ./internal/server/pushstate -count=1 -run '^TestASupersededTermCommitsNothingAndSaysSo$'
func TestASupersededTermCommitsNothingAndSaysSo(t *testing.T) {
	ctx := context.Background()
	dsn := durableDSN(t)
	clk := newFakeClock("2026-12-01T00:00:00Z")
	ops := pusherOf(acmeOps, "push:node_holds")

	oldStore := openStore(t, dsn)
	if err := oldStore.BeginSchedulingLeadership(ctx); err != nil {
		t.Fatal(err)
	}
	old := newHarness(t, oldStore, clk).load().run()
	old.push(ops, extapi.KindNodeHolds, 1, opsHolds)

	current := openStore(t, dsn)
	if err := current.BeginSchedulingLeadership(ctx); err != nil {
		t.Fatal(err)
	}

	_, w := old.try(ops, extapi.KindNodeHolds, 2, opsHoldsMore)
	if w == nil || w.Code != "PLUGIN_STATE_TERM_ENDED" || w.Params["kind"] != extapi.KindNodeHolds || w.RetryAfterMS <= 0 {
		t.Fatalf("a push to a superseded term = %+v, want PLUGIN_STATE_TERM_ENDED with a retry", w)
	}
	_, err := old.s.Override(ctx, OverrideRequest{Owner: "acme_ops", Kind: extapi.KindNodeHolds, Entry: "12", Action: OverrideDelete, Reason: "r", ByUser: 1})
	var pe *messages.ProductError
	if !errors.As(err, &pe) || pe.Code() != "PLUGIN_STATE_TERM_ENDED" || pe.Params()["kind"] != extapi.KindNodeHolds {
		t.Fatalf("an override asked of a superseded term = %v, want PLUGIN_STATE_TERM_ENDED", err)
	}

	snap, err := current.LoadPushedState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Owners) != 1 || snap.Owners[0].Generation != 1 || len(snap.Overrides) != 0 {
		t.Fatalf("the superseded term wrote: owners=%+v overrides=%+v", snap.Owners, snap.Overrides)
	}
}
