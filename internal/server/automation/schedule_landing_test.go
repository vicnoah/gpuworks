package automation

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/yieldpolicy"
)

// refusedForLanding is the error the platform answers a sleep with while a
// wake of the instances is in flight (the app adapter wraps the
// SLEEP_WAKE_IN_FLIGHT product error the same way).
var refusedForLanding = fmt.Errorf("%w: SLEEP_WAKE_IN_FLIGHT", ErrWakeLanding)

func sleepAtNine(start time.Time) Schedule {
	return Schedule{ID: 1, DeploymentID: 7, Action: "sleep", SleepLevel: 2, Weekdays: AllWeekdays, Minute: 21 * 60, Location: shanghai, LastFiredAt: start.Add(-time.Hour)}
}

// A scheduled sleep that falls due while one replica's wake is in flight
// puts the others to sleep at once and holds that one back, which is no
// failure: the claimed occurrence waits for its wake to land, ordering its
// sleep again each tick, and puts it to sleep once it has.
func TestAScheduledSleepHoldsBackAReplicaStillWaking(t *testing.T) {
	w := newFakeWorld()
	nine := time.Date(2026, 10, 26, 21, 0, 0, 0, shanghai)
	w.schedules = []Schedule{sleepAtNine(nine)}
	w.awakeInsts = map[uint][]string{7: {"a", "b"}}
	w.waking = map[uint][]string{7: {"b"}}
	e, c := newEvaluator(w, nine.Add(time.Minute))
	e.Tick()
	if !slices.Equal(w.orders, []string{"sleep 7 L2"}) || !slices.Equal(w.events, []string{"7 AUTO_SLEEP"}) || !w.fired[1].Equal(nine) {
		t.Fatalf("with b waking: orders %v events %v claimed %v", w.orders, w.events, w.fired[1])
	}
	if got := w.params[0]["instances"]; !slices.Equal(got.([]string), []string{"a"}) {
		t.Fatalf("AUTO_SLEEP instances = %v, want the replica that slept", got)
	}
	c.t = nine.Add(2 * time.Minute)
	e.Tick()
	if len(w.events) != 1 || w.orders[len(w.orders)-1] != "sleep 7 L2 b" {
		t.Fatalf("while b wakes: orders %v events %v", w.orders, w.events)
	}

	w.waking = nil
	c.t = nine.Add(3 * time.Minute)
	e.Tick()
	e.Tick()
	if !slices.Equal(w.events, []string{"7 AUTO_SLEEP", "7 AUTO_SLEEP"}) || len(e.sleepsAwaiting) != 0 {
		t.Fatalf("once b's wake landed: events %v waiting %v", w.events, e.sleepsAwaiting)
	}
	if p := w.params[1]; !slices.Equal(p["instances"].([]string), []string{"b"}) || p["scheduled_at"] != nine.UTC().Format(time.RFC3339) || p["level"] != 2 {
		t.Fatalf("second AUTO_SLEEP = %v, want b for the 21:00 occurrence", p)
	}
	for _, held := range w.held {
		if !held {
			t.Fatal("a scheduled sleep was not held")
		}
	}
}

// With every replica still waking the order is refused (ErrWakeLanding),
// which is no failure either: the claimed occurrence waits in this term's
// memory and is carried out, for the deployment as a whole, once the wake
// lands; a schedule deleted in the meantime is dropped.
func TestAScheduledSleepOfOnlyWakingReplicasWaitsForThem(t *testing.T) {
	nine := time.Date(2026, 10, 26, 21, 0, 0, 0, shanghai)
	w := newFakeWorld()
	w.schedules = []Schedule{sleepAtNine(nine)}
	w.awakeInsts = map[uint][]string{7: {"a"}}
	w.waking = map[uint][]string{7: {"a"}}
	e, c := newEvaluator(w, nine.Add(time.Minute))
	e.Tick()
	if !slices.Equal(w.orders, []string{"sleep 7 L2"}) || len(w.events) != 0 || !w.fired[1].Equal(nine) {
		t.Fatalf("refused after the claim: orders %v events %v claimed %v", w.orders, w.events, w.fired[1])
	}
	w.waking = nil
	c.t = nine.Add(6 * time.Minute)
	e.Tick()
	e.Tick()
	if !slices.Equal(w.orders, []string{"sleep 7 L2", "sleep 7 L2"}) || !slices.Equal(w.events, []string{"7 AUTO_SLEEP"}) {
		t.Fatalf("once the wake landed: orders %v events %v", w.orders, w.events)
	}
	if p := w.params[0]; p["scheduled_at"] != nine.UTC().Format(time.RFC3339) || p["instances"] != nil {
		t.Fatalf("carried out as %v, want the 21:00 occurrence of the whole deployment", p)
	}

	// Deleted while it waited: dropped, not carried out.
	w = newFakeWorld()
	w.schedules = []Schedule{sleepAtNine(nine)}
	w.sleepErr = refusedForLanding
	e, c = newEvaluator(w, nine.Add(time.Minute))
	e.Tick()
	w.sleepErr, w.schedules = nil, nil
	c.t = nine.Add(2 * time.Minute)
	e.Tick()
	if len(w.orders) != 1 || len(w.events) != 0 || len(e.sleepsAwaiting) != 0 {
		t.Fatalf("a deleted schedule's sleep: orders %v events %v waiting %v", w.orders, w.events, e.sleepsAwaiting)
	}
}

// A wait that outlasts the occurrence's catch-up window gives the sleep up,
// with a coded SCHEDULE_ACTION_SKIPPED and never a SCHEDULE_ACTION_FAILED.
// (The guard stops holding a wake back after planning.WakeLandingLimit, far
// shorter; this is the term's memory giving up all the same.)
func TestAScheduledSleepAWakeOutlastsIsSkippedWithACode(t *testing.T) {
	nine := time.Date(2026, 10, 26, 21, 0, 0, 0, shanghai)
	w := newFakeWorld()
	w.schedules = []Schedule{sleepAtNine(nine)}
	w.sleepErr = refusedForLanding
	e, c := newEvaluator(w, nine.Add(time.Minute))
	e.Tick()
	c.t = nine.Add(DefaultCatchUp - time.Minute)
	e.Tick()
	if len(w.events) != 0 {
		t.Fatalf("within the window: events %v", w.events)
	}
	c.t = nine.Add(DefaultCatchUp + time.Minute)
	e.Tick()
	e.Tick()
	if !slices.Equal(w.events, []string{"7 SCHEDULE_ACTION_SKIPPED"}) {
		t.Fatalf("events %v, want one skip", w.events)
	}
	p := w.params[0]
	if p["reason_code"] != ReasonWakeLanding || p["action"] != "sleep" || p["level"] != 2 || p["schedule_id"] != uint(1) ||
		p["trigger"] != TriggerSchedule || p["scheduled_at"] != nine.UTC().Format(time.RFC3339) {
		t.Fatalf("skip params %v", p)
	}
	if len(w.orders) != 2 || !w.fired[1].Equal(nine) {
		t.Fatalf("orders %v claimed %v", w.orders, w.fired[1])
	}
}

// A stale occurrence is only marked handled, as before: no event.
func TestAStaleScheduledSleepWithNoWakeInFlightIsOnlyMarked(t *testing.T) {
	nine := time.Date(2026, 10, 26, 21, 0, 0, 0, shanghai)
	w := newFakeWorld()
	w.schedules = []Schedule{sleepAtNine(nine)}
	e, _ := newEvaluator(w, nine.Add(DefaultCatchUp+time.Minute))
	e.Tick()
	if len(w.orders) != 0 || len(w.events) != 0 || !w.fired[1].Equal(nine) {
		t.Fatalf("orders %v events %v claimed %v", w.orders, w.events, w.fired[1])
	}
}

// The arbiter meets the same refusal when a holder's wake was ordered after
// its look: no failure is recorded, and the next look puts it to sleep.
func TestAYieldRefusedForAWakeInFlightIsNoFailure(t *testing.T) {
	w := newResidencyWorld()
	w.levels[1], w.levels[2] = pol(yieldpolicy.Idle), pol(yieldpolicy.Anytime)
	w.asleep[1] = true
	w.yieldErr = refusedForLanding
	w.blocking[1] = Blocking{Holders: []Holder{{DeploymentID: 2, Policy: pol(yieldpolicy.Anytime)}}}
	w.waiters = []Waiter{{DeploymentID: 1, Policy: pol(yieldpolicy.Idle), Since: t0}}
	e, c := newResidencyEvaluator(w, t0)
	e.residency(c.t)
	if len(w.yields) != 1 || len(w.eventsFor(2)) != 0 {
		t.Fatalf("yields %v events %v, want one refused yield and no event", w.yields, w.eventsFor(2))
	}
	if _, ok := e.res.preempted[2]; ok {
		t.Fatal("a holder that did not sleep was queued to resume")
	}

	w.yieldErr = nil
	c.t = t0.Add(startingPoll)
	e.residency(c.t)
	if got := w.eventsFor(2); len(got) != 1 || got[0] != "2 AUTO_SLEEP preempt/rank" {
		t.Fatalf("events = %v, want the yield on the next look", got)
	}
}
