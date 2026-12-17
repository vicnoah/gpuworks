package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// announcedNodeDeletions follows st's NodeFleetTopic and answers, each time
// it is called, the nodes announced deleted since the last call: what
// forgetDeletedNodes acts on.
func announcedNodeDeletions(t *testing.T, st *store.Store) func() []uint {
	t.Helper()
	sub := st.Bus.Subscribe(64, store.NodeFleetTopic)
	t.Cleanup(sub.Close)
	return func() []uint {
		var out []uint
		for {
			select {
			case ev := <-sub.C():
				if c, ok := store.NodeFleetChangeOf(ev); ok && c.Kind == store.NodeDeleted {
					out = append(out, c.NodeID)
				}
			default:
				return out
			}
		}
	}
}

// readingNodes is the store's ExistingNodeIDs, counted, whose next read can
// be made to fail the way a busy database does.
type readingNodes struct {
	st       *store.Store
	mu       sync.Mutex
	reads    int
	failNext bool
	failed   chan struct{}
}

func (r *readingNodes) ExistingNodeIDs(ctx context.Context, ids []uint) (map[uint]bool, error) {
	r.mu.Lock()
	r.reads++
	fail := r.failNext
	r.failNext = false
	r.mu.Unlock()
	if fail {
		r.failed <- struct{}{}
		return nil, errors.New("database is locked")
	}
	return r.st.ExistingNodeIDs(ctx, ids)
}

func (r *readingNodes) readCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

// A node is forgotten (its agent session and card checks)
// whoever deleted it: a sweep's DeleteNodes and a create's rollback through
// DeleteNode alike, where the callers used to forget it themselves and the
// sweeps and rollbacks did not (ADR 0138 decision 6). The events waiting are
// taken in one wake: one read and one call per forget for the whole set. A
// node still there is never forgotten, and a failed read forgets nothing
// until it is tried again, with no fleet change needed.
//
//	go test -tags tenantguard -count=1 -run '^TestDeletedNodesAreForgottenWhoeverDeletedThem$' ./internal/server/app/
func TestDeletedNodesAreForgottenWhoeverDeletedThem(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ids := map[string]uint{}
	register := func(names ...string) {
		for _, name := range names {
			n, err := st.RegisterNode(name, store.HashToken(name), name)
			if err != nil {
				t.Fatal(err)
			}
			ids[name] = n.ID
		}
	}
	register("swept-1", "swept-2", "swept-3", "rolled-back", "late-1", "late-2")
	sub := st.Bus.Subscribe(nodeForgetBuffer, store.NodeFleetTopic)
	defer sub.Close()
	// A node added is a fleet change too; it is read as still there.
	register("kept")

	// The sweep deletes its nodes before forgetting starts, so their events
	// and the added node's are all waiting at the first wake.
	results, err := st.DeleteNodes([]string{"swept-1", "swept-2", "swept-3"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Err != nil {
			t.Fatalf("sweep of %s: %v", r.UUID, r.Err)
		}
	}
	reader := &readingNodes{st: st, failed: make(chan struct{}, 1)}
	sessions, cards := make(chan []uint, 16), make(chan []uint, 16)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		forgetFrom(ctx, sub, reader, nil, 300*time.Millisecond,
			func(ids []uint) { sessions <- slices.Clone(ids) },
			func(ids []uint) { cards <- slices.Clone(ids) })
	}()
	defer func() { cancel(); <-done }()

	forgotten := func(what string, want ...uint) {
		t.Helper()
		slices.Sort(want)
		for _, ch := range []chan []uint{sessions, cards} {
			var got []uint
			for !slices.Equal(got, want) {
				select {
				case ids := <-ch:
					for _, id := range ids {
						if !slices.Contains(want, id) {
							t.Fatalf("%s: forgot %v, want %v: node %d is still there or was not deleted now", what, ids, want, id)
						}
					}
					got = append(got, ids...)
					slices.Sort(got)
				case <-time.After(5 * time.Second):
					t.Fatalf("%s: forgot %v, want %v", what, got, want)
				}
			}
		}
	}

	forgotten("a sweep", ids["swept-1"], ids["swept-2"], ids["swept-3"])
	if n := reader.readCount(); n != 1 {
		t.Fatalf("the four waiting events took %d reads, want one wake that reads once", n)
	}

	if err := st.DeleteNode("rolled-back"); err != nil {
		t.Fatal(err)
	}
	forgotten("a rollback", ids["rolled-back"])

	reader.mu.Lock()
	reader.failNext = true
	reader.mu.Unlock()
	if err := st.DeleteNode("late-1"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reader.failed:
	case <-time.After(5 * time.Second):
		t.Fatal("the deletion was not read")
	}
	select {
	case ids := <-sessions:
		t.Fatalf("a failed read forgot %v", ids)
	case <-time.After(50 * time.Millisecond):
	}
	// With no fleet change after it, the failed read is tried again.
	forgotten("the retry after a failed read", ids["late-1"])
	if err := st.DeleteNode("late-2"); err != nil {
		t.Fatal(err)
	}
	forgotten("a deletion after the retry", ids["late-2"])
}
