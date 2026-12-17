package store

import (
	"context"
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// Pushed state is written by the leader's term alone: once another
// process's term has begun on the same database, a batch from the term it
// superseded (its last tick, its final commit as it stops) is refused whole
// with the scheduling generation's error, and nothing of it is written,
// while the new term's own batches commit (ADR 0109 decision 2, GWKS-914).
//
//	go test ./internal/server/store -count=1 -run '^TestPushedStateFromASupersededTermIsNotWritten$'
func TestPushedStateFromASupersededTermIsNotWritten(t *testing.T) {
	const name = "store_pushed_state_term"
	ctx := context.Background()
	old, err := Open(memdb.DSN(t, name), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Close() })
	if err := old.BeginSchedulingLeadership(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := old.WritePushedState(ctx, holdsBatch(1, 12)); err != nil {
		t.Fatalf("a batch in the current term: %v", err)
	}

	current, err := Open(memdb.DSN(t, name), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = current.Close() })
	if err := current.BeginSchedulingLeadership(t.Context()); err != nil {
		t.Fatal(err)
	}

	stale := holdsBatch(2, 9)
	stale.Down = []pstate.Down{{Owner: "acme_ops", SinceMS: 5}}
	stale.Overrides = []pstate.Override{{Owner: "acme_ops", Kind: extapi.KindNodeHolds, EntryKey: "12", Generation: 1, Action: pstate.OverrideDelete, ByUser: 1, AtMS: 5, Reason: "r"}}
	stale.Clock = &pstate.Clock{HWMMS: 99}
	_, err = old.WritePushedState(ctx, stale)
	if !errors.Is(err, ErrStaleSchedulingGeneration) {
		t.Fatalf("pushed state from a superseded term = %v, want ErrStaleSchedulingGeneration", err)
	}
	snap, err := current.LoadPushedState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Owners) != 1 || snap.Owners[0].Generation != 1 || len(snap.Rows.NodeHolds) != 1 || snap.Rows.NodeHolds[0].NodeID != 12 {
		t.Fatalf("the superseded term's table was written: owners=%+v holds=%+v", snap.Owners, snap.Rows.NodeHolds)
	}
	if len(snap.Down) != 0 || len(snap.Overrides) != 0 || snap.Clock != nil {
		t.Fatalf("the superseded term's batch was written in part: down=%+v overrides=%+v clock=%+v", snap.Down, snap.Overrides, snap.Clock)
	}

	if _, err := current.WritePushedState(ctx, holdsBatch(2, 9)); err != nil {
		t.Fatalf("a batch of the current term: %v", err)
	}
}

// holdsBatch is acme_ops's node holds table at gen, holding node.
func holdsBatch(gen, node int64) *pstate.Batch {
	w := pstate.TableWrite{Record: pstate.Owner{Owner: "acme_ops", Kind: extapi.KindNodeHolds, Schema: 1, Generation: gen, Digest: "sha256:x"}}
	w.Insert.NodeHolds = []pstate.NodeHold{{Owner: "acme_ops", NodeID: node, Code: "ACME_MAINTENANCE"}}
	return &pstate.Batch{Tables: []pstate.TableWrite{w}}
}
