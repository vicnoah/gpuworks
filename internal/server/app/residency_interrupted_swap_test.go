package app

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/automation"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// heldFor is the residency adapter with the gateway's held requests named by
// the test: a request held for each deployment in held, read as the
// production Waiters reads a held one. Everything else - the ledger, the
// wakes, the yields, what blocks a wake - is the production adapter's.
type heldFor struct {
	*residencyAdapter
	held  []uint
	since time.Time
}

func (h *heldFor) Waiters() ([]automation.Waiter, error) {
	var out []automation.Waiter
	for _, id := range h.held {
		dep, ok := h.wakeableByRequest(id)
		if !ok {
			continue
		}
		out = append(out, automation.Waiter{DeploymentID: id, Policy: dep.Policy(), Since: h.since})
	}
	return out, nil
}

// report is the agent's running report of an instance at a sleep level.
func report(t *testing.T, st *store.Store, uuid string, level int) {
	t.Helper()
	if err := st.UpdateInstanceStatus(proto.InstanceStatus{UUID: uuid, State: proto.InstRunning, SleepLevel: level}); err != nil {
		t.Fatal(err)
	}
}

// awakeOnTheCard are the fixture's instances ordered awake, of the two that
// share its one card.
func awakeOnTheCard(t *testing.T, st *store.Store) []string {
	t.Helper()
	var out []string
	for _, uuid := range []string{"auto-1", "batch-1"} {
		if intentOf(t, st, uuid) == 0 {
			out = append(out, uuid)
		}
	}
	return out
}

// GWKS-979: a swap interrupted while the wake it ordered has not landed
// must not end with both deployments of one card awake.
//
// batch is woken for a request; before its engine reports awake (the agent
// is cut off from the leader, or every member's storage stalls), a request
// for auto, which ranks above it, would make it give its card up. Its last
// report still says it sleeps - from before the wake - so a sleep ordered
// now reads as one that has landed: the ledger charges it only its residue,
// the card looks free and auto's wake is let through while batch's engine
// wakes. When batch then reports the wake that was sent before the cut, its
// sleep reads as one that has not landed, whose wake takes no room; the
// next request for batch, seen by an arbiter that did not order its wake (a
// new leadership term's, or one past its wake repeat), wakes it again on
// the room auto holds. Both are awake and nothing waits for the card, so
// they stay awake.
//
// A holder whose own wake has not landed is put to sleep only once it
// serves: auto waits for batch's wake, then batch gives its card up.
func TestAnInterruptedSwapDoesNotLeaveBothDeploymentsOfACardAwake(t *testing.T) {
	res, auto, st, dep, batch := residencyFixture(t)
	res.now = time.Now
	auto.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	// batch sleeps too, at L1 by the platform's choice: a request wakes it.
	if err := st.OrderInstancesSleep(batch.ID, []string{"batch-1"}, proto.SleepLevelL1, proto.SleepModeWait); err != nil {
		t.Fatal(err)
	}
	report(t, st, "batch-1", proto.SleepLevelL1)
	held := &heldFor{residencyAdapter: res, since: time.Now()}
	e := automation.New(auto, auto, auto.log).WithResidency(held, held)

	// A request for batch: the card is free and its wake is ordered. The
	// agent does not report it awake yet.
	held.held = []uint{batch.ID}
	e.Tick()
	if got := awakeOnTheCard(t, st); len(got) != 1 || got[0] != "batch-1" {
		t.Fatalf("awake after batch's wake = %v, want [batch-1]", got)
	}

	// A request for auto, which ranks above batch, while batch's wake has
	// not landed. The arbiter looks again, as it does while a yield lands.
	held.held = []uint{dep.ID}
	e.Tick()
	e.Tick()
	if intentOf(t, st, "batch-1") != 0 || intentOf(t, st, "auto-1") == 0 {
		t.Errorf("batch put to sleep before its wake landed (batch intent %d, auto intent %d)", intentOf(t, st, "batch-1"), intentOf(t, st, "auto-1"))
	}

	// The agent comes back: batch's wake, sent before the cut, has landed.
	// The next request is for batch again, and auto's still waits. It
	// reaches an arbiter that has not ordered batch's wake itself: the one
	// of a new leadership term (or one past its wake repeat, which is all it
	// keeps of that wake).
	report(t, st, "batch-1", 0)
	held.held = []uint{batch.ID, dep.ID}
	e = automation.New(auto, auto, auto.log).WithResidency(held, held)
	e.Tick()
	e.Tick()
	if got := awakeOnTheCard(t, st); len(got) > 1 {
		t.Fatalf("both deployments of the card ordered awake: %v", got)
	}

	// Every order lands and the swap finishes: batch, which serves now,
	// gives its card to auto, whose request still waits.
	held.held = []uint{dep.ID}
	for i := 0; i < 3; i++ {
		for _, uuid := range []string{"auto-1", "batch-1"} {
			report(t, st, uuid, intentOf(t, st, uuid))
		}
		e.Tick()
		if got := awakeOnTheCard(t, st); len(got) > 1 {
			t.Fatalf("both deployments of the card ordered awake while the swap lands: %v", got)
		}
	}
	if got := awakeOnTheCard(t, st); len(got) != 1 || got[0] != "auto-1" {
		t.Fatalf("awake once the swap settled = %v, want [auto-1]", got)
	}
}
