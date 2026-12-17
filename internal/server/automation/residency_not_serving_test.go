package automation

import (
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/yieldpolicy"
)

// A holder still starting is asked nothing, whatever ranks the waiter has:
// it has served nothing yet. Once it serves, its idle time counts from then.
func TestAHolderStillStartingIsNotAskedToYield(t *testing.T) {
	w := newResidencyWorld()
	const batch, nightly = 1, 2
	w.levels[batch], w.levels[nightly] = pol(yieldpolicy.Anytime), pol(yieldpolicy.TimeSlice)
	w.asleep[batch] = true
	starting := Holder{DeploymentID: nightly, Policy: pol(yieldpolicy.TimeSlice), Instances: []string{"n-1"}, Starting: true}
	w.blocking[batch] = Blocking{Holders: []Holder{starting}}
	w.waiters = []Waiter{{DeploymentID: batch, Policy: pol(yieldpolicy.Anytime), Since: t0}}
	e, c := newResidencyEvaluator(w, t0)
	c.t = t0.Add(time.Hour)
	e.residency(c.t)
	if len(w.yields) != 0 {
		t.Fatalf("a starting holder was put to sleep: %v", w.yields)
	}
	if after, ok := e.residencyDue(); !ok || after != startingPoll {
		t.Fatalf("next look in %v (%v), want the starting poll", after, ok)
	}
	// It serves now: idle for its 30 s from here, not from an hour ago.
	starting.Starting = false
	w.blocking[batch] = Blocking{Holders: []Holder{starting}}
	e.residency(c.t)
	c.t = c.t.Add(29 * time.Second)
	e.residency(c.t)
	if len(w.yields) != 0 {
		t.Fatalf("yielded before 30 s of serving idle: %v", w.yields)
	}
	c.t = c.t.Add(time.Second)
	e.residency(c.t)
	if !slices.Equal(w.yields, []string{"2 abort=false"}) {
		t.Fatalf("did not yield once idle 30 s after starting: %v", w.yields)
	}
}

// A holder whose own wake has not landed is asked nothing, whatever rank the
// waiter has (GWKS-979): its last report, from before the wake, would make a
// sleep ordered now read as landed, and the waiter would wake on the cards
// it wakes on. Once it serves, its turn counts from then.
func TestAHolderWhoseWakeHasNotLandedIsNotAskedToYield(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.TimeSlice), pol(yieldpolicy.Anytime)
	w.asleep[a] = true
	waking := Holder{DeploymentID: b, Policy: pol(yieldpolicy.Anytime), Instances: []string{"b-1"}, Waking: true}
	w.blocking[a] = Blocking{Holders: []Holder{waking}}
	w.waiters = []Waiter{{DeploymentID: a, Policy: pol(yieldpolicy.TimeSlice), Since: t0}}
	e, c := newResidencyEvaluator(w, t0)
	// The arbiter of a new term: it knows nothing of b's wake.
	c.t = t0.Add(time.Hour)
	e.residency(c.t)
	if len(w.yields) != 0 {
		t.Fatalf("a holder whose wake has not landed was put to sleep: %v", w.yields)
	}
	if after, ok := e.residencyDue(); !ok || after != startingPoll {
		t.Fatalf("next look in %v (%v), want the starting poll", after, ok)
	}
	// Its wake lands: a ranks above b, which gives its cards up at once.
	waking.Waking = false
	w.blocking[a] = Blocking{Holders: []Holder{waking}}
	c.t = c.t.Add(startingPoll)
	e.residency(c.t)
	if !slices.Equal(w.yields, []string{"2 abort=true"}) {
		t.Fatalf("did not yield once its wake landed: %v", w.yields)
	}
}

// Two time-sliced holders: one whose wake has not landed has its turn count
// from when it serves, not from when the arbiter first looked at it.
func TestAWakingHoldersTurnCountsFromWhenItServes(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.TimeSlice), pol(yieldpolicy.TimeSlice)
	w.asleep[a] = true
	w.activity[b] = Activity{InFlight: 1, LastRequest: t0}
	waking := Holder{DeploymentID: b, Policy: pol(yieldpolicy.TimeSlice), Instances: []string{"b-1"}, Waking: true}
	w.blocking[a] = Blocking{Holders: []Holder{waking}}
	w.waiters = []Waiter{{DeploymentID: a, Policy: pol(yieldpolicy.TimeSlice), Since: t0}}
	e, c := newResidencyEvaluator(w, t0)
	turn := pol(yieldpolicy.TimeSlice).Turn()
	c.t = t0.Add(turn)
	e.residency(c.t)
	// It serves from here, busy: its whole turn is still ahead of it.
	waking.Waking = false
	w.blocking[a] = Blocking{Holders: []Holder{waking}}
	c.t = c.t.Add(startingPoll)
	e.residency(c.t)
	c.t = c.t.Add(turn - time.Second)
	e.residency(c.t)
	if len(w.yields)+len(w.drains) != 0 {
		t.Fatalf("gave way before a whole turn of serving: yields %v drains %v", w.yields, w.drains)
	}
	c.t = c.t.Add(time.Second)
	e.residency(c.t)
	if len(w.yields)+len(w.drains) == 0 {
		t.Fatal("did not give way once its turn of serving ended")
	}
}
