package automation

import (
	"errors"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/yieldpolicy"
)

// A tick looks at every card; a look between ticks only at the cards the
// last look found, and at none when it found none. A card that comes to
// overlap in between waits for the next tick.
func TestLooksBetweenTicksReadOnlyTheCardsKnownToOverlap(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.Idle), pol(yieldpolicy.TimeSlice)
	w.activity[a] = Activity{InFlight: 1, LastRequest: t0}
	e, c := restarted(w, t0)
	e.Tick()
	e.due(c.t)
	if !slices.Equal(w.overlapLooks, []bool{false}) {
		t.Fatalf("looks = %v, want one full look on the tick and none between with nothing known", w.overlapLooks)
	}

	w.awake[a], w.awake[b] = t0.Add(-time.Hour), t0.Add(-time.Minute)
	w.overlaps = []Overlap{overlapOf(w, a, b)}
	c.t = t0.Add(time.Second)
	e.Tick()
	// Another card comes to overlap between ticks.
	other := overlapOf(w, a, b)
	other.GPU = 1
	w.overlaps = append(w.overlaps, other)
	c.t = c.t.Add(busyPoll)
	e.due(c.t)
	if !slices.Equal(w.overlapLooks, []bool{false, false, true}) {
		t.Fatalf("looks = %v, want full, full, then one narrowed to the known card", w.overlapLooks)
	}
	if len(e.res.overlaps) != 1 || e.res.overlaps[0].GPU != 0 {
		t.Fatalf("known cards = %v, want card 0 alone until the next tick", e.res.overlaps)
	}
	c.t = c.t.Add(time.Second)
	e.Tick()
	if len(e.res.overlaps) != 2 {
		t.Fatalf("known cards = %v, want both once a tick looked", e.res.overlaps)
	}
}

// The overlap's next look stands across a look at the waiters (a nudge or a
// demand), which starts the waiters' own due time afresh.
func TestAnOverlapsDueTimeOutlastsALookAtTheWaiters(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.Idle), pol(yieldpolicy.TimeSlice)
	w.activity[a] = Activity{InFlight: 1, LastRequest: t0}
	w.awake[a], w.awake[b] = t0.Add(-time.Hour), t0.Add(-time.Minute)
	w.overlaps = []Overlap{overlapOf(w, a, b)}
	e, c := restarted(w, t0)
	e.Tick()
	if after, ok := e.residencyDue(); !ok || after != busyPoll {
		t.Fatalf("next look in %v (%v), want the busy poll", after, ok)
	}
	c.t = t0.Add(time.Second)
	e.residency(c.t)
	if after, ok := e.residencyDue(); !ok || after != busyPoll-time.Second {
		t.Fatalf("after a look at the waiters: next look in %v (%v), want what was left of the busy poll", after, ok)
	}
}

// A member not serving yet holds the overlap up, but is not marked as a
// holder last seen starting: it is usually the waiter, and only a holder's
// judgement clears that mark. Its turn counts from its instance events.
func TestAnOverlapMemberNotServingYetIsNotMarkedStarting(t *testing.T) {
	for _, field := range []string{"starting", "waking"} {
		t.Run(field, func(t *testing.T) {
			w := newResidencyWorld()
			const a, b = 1, 2
			w.levels[a], w.levels[b] = pol(yieldpolicy.Anytime), pol(yieldpolicy.Idle)
			o := overlapOf(w, a, b)
			if field == "starting" {
				o.Holders[1].Starting = true
			} else {
				o.Holders[1].Waking = true
			}
			w.overlaps = []Overlap{o}
			e, _ := restarted(w, t0)
			e.Tick()
			if len(e.res.starting) != 0 {
				t.Fatalf("starting = %v, want no mark from the overlap look", e.res.starting)
			}
		})
	}
}

// A look between ticks whose overlap read fails is tried again startingPoll
// later, not at once: the look stays due, and the leader's loop does not
// spin on a database that is failing. Once the read works again the card is
// corrected as before.
func TestAFailedOverlapReadIsTriedAgainAfterAPause(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.Idle), pol(yieldpolicy.TimeSlice)
	w.activity[a] = Activity{InFlight: 1, LastRequest: t0}
	w.awake[a], w.awake[b] = t0.Add(-time.Hour), t0.Add(-time.Minute)
	w.overlaps = []Overlap{overlapOf(w, a, b)}
	e, c := restarted(w, t0)
	e.Tick()
	if after, ok := e.residencyDue(); !ok || after != busyPoll {
		t.Fatalf("next look %v %v, want the busy holder looked at again in %v", after, ok, busyPoll)
	}

	w.overlapErr = errors.New("database is locked")
	c.t = c.t.Add(busyPoll)
	looks := len(w.overlapLooks)
	for i := 0; i < 5; i++ {
		e.due(c.t)
		after, ok := e.residencyDue()
		if !ok || after <= 0 || after > startingPoll {
			t.Fatalf("look %d after a failed read: next in %v (%v), want a pause of at most %v, not at once", i, after, ok, startingPoll)
		}
		c.t = c.t.Add(after)
	}
	if got := len(w.overlapLooks) - looks; got != 5 {
		t.Fatalf("overlap reads = %d over five pauses, want one per pause", got)
	}

	// The read works again and the busy holder stops being busy: the card
	// is corrected.
	w.overlapErr = nil
	w.activity[a] = Activity{LastRequest: t0}
	c.t = c.t.Add(time.Hour)
	e.due(c.t)
	if !w.asleep[a] && !w.asleep[b] {
		t.Fatalf("after the read recovered neither %d nor %d was put to sleep; recorded %v", a, b, w.events)
	}
}
