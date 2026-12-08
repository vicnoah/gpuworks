//go:build linux && dqlite

package app

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// A controller that loses the database leadership to another member records
// the loss and returns, on three real voters: the member's local-only
// scheduling pool cannot reach the database while another member leads, and
// the loss used to wait on it until this member led again (19 s to 47 min in a
// soak). When this member leads again its controller starts at once and the
// scheduling generation advances exactly once for the new term.
func TestControllerLeadershipLossToAnotherMemberReturnsOnRealVoters(t *testing.T) {
	f := newCandidateGrantFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	leader := -1
	for i, db := range f.databases {
		l, err := db.Leader(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if l.ID == db.ID {
			leader = i
		}
	}
	if leader < 0 {
		t.Fatal("no member leads the database")
	}
	other := (leader + 1) % len(f.databases)
	st := f.stores[leader]

	starts := make(chan struct{}, 4)
	losses := make(chan error, 4)
	supervised, stop := context.WithCancel(ctx)
	defer stop()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		// onRole is runLeaderController's: begin on gaining, record on losing.
		superviseController(supervised, st.LocalSchedulingLeader, func(run context.Context) {
			starts <- struct{}{}
			<-run.Done()
		}, slog.New(slog.NewTextHandler(io.Discard, nil)), 100*time.Millisecond, 2*time.Second, func(lead bool) error {
			if lead {
				return st.BeginSchedulingLeadership(supervised)
			}
			err := st.NoteSchedulingLeadership(supervised, false)
			losses <- err
			return err
		}, nil)
	}()
	defer func() { stop(); <-stopped }()

	wait := func(what string, ch <-chan struct{}, bound time.Duration) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(bound):
			t.Fatalf("%s did not happen within %s", what, bound)
		}
	}
	wait("the controller starting on the leader", starts, 10*time.Second)
	before, err := st.SchedulingGeneration(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// handTo has member to take the leadership, as the product hands it over,
	// asking again until it leads: on a loaded machine a single transfer can
	// fail while a member catches up. Every member then names it.
	handTo := func(to int) {
		t.Helper()
		removalWait(t, ctx, "the handover", func() bool {
			return store.TakeDatabaseLeadership(ctx, f.databases[to]) == nil
		})
		removalWait(t, ctx, "every member naming the new leader", func() bool {
			for _, db := range f.databases {
				l, err := db.Leader(ctx)
				if err != nil || l.ID != f.databases[to].ID {
					return false
				}
			}
			return true
		})
	}
	handTo(other)
	select {
	case err := <-losses:
		if err != nil {
			t.Fatalf("recording the loss to another member: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("recording the leadership loss did not return within 6s while another member led")
	}
	if err := st.RejectStaleSchedulingGeneration(ctx); err == nil {
		t.Fatal("after the loss the former leader may still schedule")
	}

	handTo(leader)
	wait("the controller starting again on the regained leader", starts, 10*time.Second)
	got, err := st.SchedulingGeneration(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got != before+1 {
		t.Fatalf("generation after leading again = %d, want %d (one advance for the new term)", got, before+1)
	}
}
