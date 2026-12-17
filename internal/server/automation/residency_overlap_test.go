package automation

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/yieldpolicy"
)

func (w *residencyWorld) Overlaps(on []Overlap) ([]Overlap, error) {
	w.overlapLooks = append(w.overlapLooks, on != nil)
	if w.overlapErr != nil {
		return nil, w.overlapErr
	}
	if on == nil {
		return w.overlaps, nil
	}
	// Only those cards, and only the deployments then on them, as the
	// adapter reads them: one that came onto the card since is not seen.
	known := map[uint]bool{}
	for _, k := range on {
		for _, h := range k.Holders {
			known[h.DeploymentID] = true
		}
	}
	var out []Overlap
	for _, o := range w.overlaps {
		for _, k := range on {
			if k.NodeID != o.NodeID || k.GPU != o.GPU {
				continue
			}
			seen := Overlap{NodeID: o.NodeID, GPU: o.GPU}
			for _, h := range o.Holders {
				if known[h.DeploymentID] {
					seen.Holders = append(seen.Holders, h)
				}
			}
			if len(seen.Holders) >= 2 {
				out = append(out, seen)
			}
			break
		}
	}
	return out, nil
}

// overlapOf is card 0 of node 9 with one replica of each deployment awake on
// it, deployment id d's replica named "d-1".
func overlapOf(w *residencyWorld, ids ...uint) Overlap {
	o := Overlap{NodeID: 9, GPU: 0}
	for _, id := range ids {
		o.Holders = append(o.Holders, Holder{DeploymentID: id, Policy: w.levels[id], Instances: []string{fmt.Sprintf("%d-1", id)}})
	}
	return o
}

// overlapEvents are the RESIDENCY_OVERLAP (the ones naming a card) and
// preempting AUTO_SLEEP entries,
// as "id code with/for overlap".
func (w *residencyWorld) overlapEvents() []string {
	var out []string
	for i, ev := range w.events {
		p := w.params[i]
		switch {
		case p["gpu"] != nil:
			out = append(out, fmt.Sprintf("%s with=%v gpu=%v", ev, p["for_deployment"], p["gpu"]))
		case p["trigger"] == TriggerPreempt:
			out = append(out, fmt.Sprintf("%s for=%v reason=%v overlap=%v abort=%v", ev, p["for_deployment"], p["reason"], p["overlap"], p["abort"]))
		}
	}
	return out
}

// Two time-sliced deployments awake on a card that cannot hold both, no one
// waiting: the one whose turn began first is the holder, and once it has
// served its turn it sleeps for the other, busy as it is, with mode=wait
// (abort false, no drain) whatever its unfinished setting.
func TestAnOverlapOnACardIsCorrectedByTheEarliersPolicy(t *testing.T) {
	w := newResidencyWorld()
	// The earlier one has the larger id: the order is by when each began
	// serving, not by id.
	const a, b = 2, 1
	w.levels[a], w.levels[b] = pol(yieldpolicy.TimeSlice), pol(yieldpolicy.TimeSlice)
	w.activity[a] = Activity{InFlight: 2, LastRequest: t0}
	w.activity[b] = Activity{InFlight: 1, LastRequest: t0}
	w.inFlight["2-1"] = 2
	w.awake[a], w.awake[b] = t0.Add(-200*time.Second), t0.Add(-10*time.Second)
	w.overlaps = []Overlap{overlapOf(w, b, a)}
	e, _ := restarted(w, t0)
	e.Tick()
	if !slices.Equal(w.yields, []string{"2 abort=false"}) {
		t.Fatalf("yields = %v, want a (the earlier, its turn served) asleep with mode=wait", w.yields)
	}
	if len(w.drains) != 0 {
		t.Fatalf("drains = %v, want none: the sleep waits for what runs", w.drains)
	}
	want := []string{"2 RESIDENCY_OVERLAP with=1 gpu=0", "2 AUTO_SLEEP for=1 reason=turn overlap=true abort=false"}
	if got := w.overlapEvents(); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

// Until the holder's yield policy says so, both stay awake; the look comes
// back when its turn ends, and the overlap is recorded once while it lasts.
func TestAnOverlapWaitsForTheHoldersTurn(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.TimeSlice), pol(yieldpolicy.TimeSlice)
	w.activity[a] = Activity{InFlight: 1, LastRequest: t0}
	w.activity[b] = Activity{InFlight: 1, LastRequest: t0}
	w.awake[a], w.awake[b] = t0.Add(-60*time.Second), t0.Add(-10*time.Second)
	w.overlaps = []Overlap{overlapOf(w, a, b)}
	e, c := restarted(w, t0)
	e.Tick()
	if len(w.yields) != 0 {
		t.Fatalf("yields = %v, want none before a's turn is served", w.yields)
	}
	after, ok := e.residencyDue()
	if !ok || after != 60*time.Second {
		t.Fatalf("next look in %v (%v), want 60s: when a's 120 s turn ends", after, ok)
	}
	c.t = t0.Add(after)
	e.due(c.t)
	if !slices.Equal(w.yields, []string{"1 abort=false"}) {
		t.Fatalf("yields = %v, want a asleep once its turn ended", w.yields)
	}
	if got := w.overlapEvents(); len(got) != 2 || got[0] != "1 RESIDENCY_OVERLAP with=2 gpu=0" {
		t.Fatalf("events = %v, want one RESIDENCY_OVERLAP then the sleep", got)
	}
	// The card holds b alone now: the next look finds no overlap, and a
	// new one later is recorded again.
	w.overlaps = nil
	c.t = c.t.Add(10 * time.Second)
	e.Tick()
	w.asleep[a] = false
	w.awake[a] = c.t
	w.overlaps = []Overlap{overlapOf(w, a, b)}
	c.t = c.t.Add(10 * time.Second)
	e.Tick()
	if n := len(slices.DeleteFunc(w.overlapEvents(), func(s string) bool { return !strings.Contains(s, EventResidencyOverlap) })); n != 2 {
		t.Fatalf("events = %v, want the overlap recorded again once it came back", w.overlapEvents())
	}
}

// A replica still starting, or whose own wake has not landed, has served
// nothing: the overlap waits for it, looking again every startingPoll.
func TestAnOverlapWaitsForAReplicaNotServingYet(t *testing.T) {
	for _, field := range []string{"starting", "waking"} {
		t.Run(field, func(t *testing.T) {
			w := newResidencyWorld()
			const a, b = 1, 2
			w.levels[a], w.levels[b] = pol(yieldpolicy.Anytime), pol(yieldpolicy.Idle)
			w.awake[a], w.awake[b] = t0.Add(-time.Hour), t0.Add(-time.Second)
			o := overlapOf(w, a, b)
			if field == "starting" {
				o.Holders[1].Starting = true
			} else {
				o.Holders[1].Waking = true
			}
			w.overlaps = []Overlap{o}
			e, _ := restarted(w, t0)
			e.Tick()
			if len(w.yields) != 0 || len(w.events) != 0 {
				t.Fatalf("yields %v, events %v; want nothing while b does not serve", w.yields, w.events)
			}
			if after, ok := e.residencyDue(); !ok || after != startingPoll {
				t.Fatalf("next look in %v (%v), want %v", after, ok, startingPoll)
			}
		})
	}
}

// A card a waiter's look judged is that look's: the overlap correction
// leaves it alone, so the two never act on one holder at once.
func TestAnOverlapLeavesACardAWaiterWants(t *testing.T) {
	w := newResidencyWorld()
	const a, b, c = 1, 2, 3
	w.levels[a], w.levels[b], w.levels[c] = pol(yieldpolicy.Anytime), pol(yieldpolicy.Anytime), pol(yieldpolicy.Never)
	w.activity[a] = Activity{InFlight: 1, LastRequest: t0}
	w.activity[b] = Activity{InFlight: 1, LastRequest: t0}
	w.awake[a], w.awake[b] = t0.Add(-time.Hour), t0.Add(-time.Second)
	w.asleep[c] = true
	w.waiters = []Waiter{{DeploymentID: c, Policy: w.levels[c], Since: t0}}
	// c's waiter needs b's card and something holds it no one can move.
	w.blocking[c] = Blocking{Holders: []Holder{{DeploymentID: b, Policy: w.levels[b], Instances: []string{"2-1"}}}, Blocked: true}
	w.overlaps = []Overlap{overlapOf(w, a, b)}
	e, _ := restarted(w, t0)
	e.Tick()
	if len(w.yields) != 0 || len(w.overlapEvents()) != 0 {
		t.Fatalf("yields %v, events %v; want the card left to the waiter's look", w.yields, w.overlapEvents())
	}
}

// When the waiters cannot be read, which cards they want is unknown: the
// overlap waits for a look that knows.
func TestAnOverlapWaitsWhenTheWaitersCannotBeRead(t *testing.T) {
	w := newResidencyWorld()
	w.levels[1], w.levels[2] = pol(yieldpolicy.Anytime), pol(yieldpolicy.Anytime)
	w.overlaps = []Overlap{overlapOf(w, 1, 2)}
	src := &failingWaiters{residencyWorld: w, fail: true}
	e, c := newEvaluator(w.fakeWorld, t0)
	e.actions = w
	e.WithResidency(src, w)
	e.started = t0
	c.t = t0.Add(time.Hour)
	e.Tick()
	if len(w.yields) != 0 || len(w.events) != 0 {
		t.Fatalf("yields %v, events %v; want nothing while the waiters cannot be read", w.yields, w.events)
	}
	src.fail = false
	e.Tick()
	if len(w.yields) != 1 {
		t.Fatalf("yields = %v, want the overlap corrected once the waiters read", w.yields)
	}
}

// failingWaiters is the world with a read of the waiters that fails while
// fail is set.
type failingWaiters struct {
	*residencyWorld
	fail bool
}

func (f *failingWaiters) Waiters() ([]Waiter, error) {
	if f.fail {
		return nil, errors.New("read waiting requests: database is locked")
	}
	return f.residencyWorld.Waiters()
}

// A holder that gives its cards up only once idle and keeps getting
// requests leaves both awake; it sleeps once idle for its idle time.
func TestAnOverlapsBusyIdleHolderSleepsOnceIdle(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.Idle), pol(yieldpolicy.TimeSlice)
	w.activity[a] = Activity{InFlight: 1, LastRequest: t0}
	w.awake[a], w.awake[b] = t0.Add(-time.Hour), t0.Add(-time.Minute)
	w.overlaps = []Overlap{overlapOf(w, a, b)}
	e, c := restarted(w, t0)
	e.Tick()
	if len(w.yields) != 0 {
		t.Fatalf("yields = %v, want none while a is busy", w.yields)
	}
	if after, ok := e.residencyDue(); !ok || after != busyPoll {
		t.Fatalf("next look in %v (%v), want the busy poll", after, ok)
	}
	w.activity[a] = Activity{LastRequest: t0.Add(time.Second)}
	c.t = t0.Add(time.Second + w.levels[a].IdleRelease())
	e.Tick()
	want := []string{"1 RESIDENCY_OVERLAP with=2 gpu=0", "1 AUTO_SLEEP for=2 reason=idle overlap=true abort=false"}
	if got := w.overlapEvents(); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

// With nothing telling when either began serving, the smaller deployment id
// is the holder.
func TestAnOverlapWithNoStartsTakesTheSmallerIDAsHolder(t *testing.T) {
	w := newResidencyWorld()
	w.levels[4], w.levels[7] = pol(yieldpolicy.Anytime), pol(yieldpolicy.Anytime)
	w.overlaps = []Overlap{overlapOf(w, 7, 4)}
	e, c := restarted(w, t0)
	c.t = t0.Add(w.levels[4].IdleRelease())
	e.Tick()
	if !slices.Equal(w.yields, []string{"4 abort=false"}) {
		t.Fatalf("yields = %v, want deployment 4 asleep", w.yields)
	}
}

// The correction holds across a leader change: a new term (a new evaluator
// over the same world, its memory gone) finds the overlap again from what
// it reads, orders the same holder from the instance events, and corrects it
// when the holder's turn ends.
func TestAnOverlapIsCorrectedAcrossALeaderChange(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.TimeSlice), pol(yieldpolicy.TimeSlice)
	w.activity[a] = Activity{InFlight: 1, LastRequest: t0}
	w.activity[b] = Activity{InFlight: 1, LastRequest: t0}
	w.awake[a], w.awake[b] = t0.Add(-90*time.Second), t0.Add(-30*time.Second)
	w.overlaps = []Overlap{overlapOf(w, b, a)}
	first, _ := restarted(w, t0)
	first.Tick()
	if len(w.yields) != 0 {
		t.Fatalf("yields = %v, want none 30 s before a's turn ends", w.yields)
	}
	next, c := restarted(w, t0.Add(20*time.Second))
	next.Tick()
	if len(w.yields) != 0 {
		t.Fatalf("yields = %v, want none 10 s before a's turn ends", w.yields)
	}
	if got := w.overlapEvents(); len(got) != 2 {
		t.Fatalf("events = %v, want the overlap recorded by each term", got)
	}
	after, ok := next.residencyDue()
	if !ok || after != 10*time.Second {
		t.Fatalf("next look in %v (%v), want 10s", after, ok)
	}
	c.t = c.t.Add(after)
	next.due(c.t)
	if !slices.Equal(w.yields, []string{"1 abort=false"}) {
		t.Fatalf("yields = %v, want a asleep once its turn ended", w.yields)
	}
}
