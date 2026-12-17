package automation

import (
	"context"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/yieldpolicy"
)

func TestSharedDeploymentsTakeTurnsAndDrain(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.TimeSlice), pol(yieldpolicy.TimeSlice)
	w.asleep[b] = true
	w.activity[a] = Activity{InFlight: 2, LastRequest: t0}
	w.inFlight["a-1"] = 2
	w.blocking[b] = Blocking{Holders: []Holder{{DeploymentID: a, Policy: pol(yieldpolicy.TimeSlice), Instances: []string{"a-1"}}}}
	e, c := newResidencyEvaluator(w, t0)
	e.res.awakeAt[a] = t0
	w.waiters = []Waiter{{DeploymentID: b, Policy: pol(yieldpolicy.TimeSlice), Since: t0}}

	c.t = t0.Add(time.Minute)
	e.residency(c.t)
	if len(w.yields)+len(w.drains) != 0 {
		t.Fatalf("a took b's cards before its turn: yields %v drains %v", w.yields, w.drains)
	}
	c.t = t0.Add(2*time.Minute + wakeRepeat)
	e.residency(c.t)
	if !slices.Equal(w.drains, []string{"1 a-1 true"}) || len(w.yields) != 0 {
		t.Fatalf("a busy shared holder must drain first: drains %v yields %v", w.drains, w.yields)
	}
	// Its requests finish within the drain: it sleeps without cutting any off.
	w.activity[a] = Activity{LastRequest: c.t}
	w.inFlight["a-1"] = 0
	c.t = c.t.Add(10 * time.Second)
	e.residency(c.t)
	if !slices.Equal(w.yields, []string{"1 abort=false"}) || !slices.Equal(w.drains, []string{"1 a-1 true", "1 a-1 false"}) {
		t.Fatalf("after draining: yields %v drains %v", w.yields, w.drains)
	}
	if got := w.eventsFor(a); !slices.Equal(got, []string{"1 AUTO_SLEEP preempt/turn"}) {
		t.Fatalf("a's events = %v", got)
	}
}

func TestADrainThatRunsOverCutsTheRestOff(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.TimeSlice), pol(yieldpolicy.Idle)
	w.asleep[b] = true
	w.activity[a] = Activity{InFlight: 1, LastRequest: t0}
	w.inFlight["a-1"] = 1
	w.blocking[b] = Blocking{Holders: []Holder{{DeploymentID: a, Policy: pol(yieldpolicy.TimeSlice), Instances: []string{"a-1"}}}}
	w.waiters = []Waiter{{DeploymentID: b, Policy: pol(yieldpolicy.Idle), Since: t0}}
	e, c := newResidencyEvaluator(w, t0)
	e.residency(c.t)
	if !slices.Equal(w.drains, []string{"1 a-1 true"}) {
		t.Fatalf("drains = %v", w.drains)
	}
	c.t = c.t.Add(29 * time.Second)
	e.residency(c.t)
	if len(w.yields) != 0 {
		t.Fatalf("cut off before the drain time: %v", w.yields)
	}
	c.t = c.t.Add(time.Second)
	e.residency(c.t)
	if !slices.Equal(w.yields, []string{"1 abort=true"}) {
		t.Fatalf("an overrun drain was not cut off: %v", w.yields)
	}
}

// A drain the term started ends with the term: the gateway that drains is
// this member's, and the next term (on any member) knows nothing of it.
func TestADrainEndsWithTheTermThatStartedIt(t *testing.T) {
	w := newResidencyWorld()
	const a, b = 1, 2
	w.levels[a], w.levels[b] = pol(yieldpolicy.TimeSlice), pol(yieldpolicy.Idle)
	w.asleep[b] = true
	w.activity[a] = Activity{InFlight: 1, LastRequest: t0}
	w.inFlight["a-1"] = 1
	w.blocking[b] = Blocking{Holders: []Holder{{DeploymentID: a, Policy: pol(yieldpolicy.TimeSlice), Instances: []string{"a-1"}}}}
	w.waiters = []Waiter{{DeploymentID: b, Policy: pol(yieldpolicy.Idle), Since: t0}}
	e, _ := newResidencyEvaluator(w, t0)
	ctx, cancel := context.WithCancel(context.Background())
	// The term ends right after its first look, mid-drain.
	cancel()
	e.Run(ctx)
	if !slices.Equal(w.drains, []string{"1 a-1 true", "1 a-1 false"}) {
		t.Fatalf("drains = %v, want the term's drain undone when it ended", w.drains)
	}
	if len(w.yields) != 0 {
		t.Fatalf("the holder was put to sleep as the term ended: %v", w.yields)
	}
}
