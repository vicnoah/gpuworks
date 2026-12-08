package app

import (
	"context"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/version"
)

// followerRuntime is a member runtime that never becomes the scheduling
// leader: it never runs what runLeaderTerm is given.
type followerRuntime struct {
	*recordingRuntime
	waited chan struct{}
}

func (r *followerRuntime) runLeaderTerm(ctx context.Context, _ *App, _ func(context.Context)) {
	close(r.waited)
	<-ctx.Done()
}

// leaderRuntime runs what runLeaderTerm is given, and says when it returned.
type leaderRuntime struct {
	*recordingRuntime
	returned chan struct{}
}

func (r *leaderRuntime) runLeaderTerm(ctx context.Context, _ *App, run func(context.Context)) {
	run(ctx)
	close(r.returned)
}

// transferringUpgrade leaves one upgrade mid-transfer in a's store, as a
// leader that is mid-batch would: only the agent upgrade Run, starting as
// leader, recovers it to observing_recovery.
func transferringUpgrade(t *testing.T, a *App) uint {
	t.Helper()
	now := time.Now().UTC()
	run, err := a.store.CreateAgentUpgrade(&store.AgentUpgradeRun{IdempotencyKey: "mid-batch", RequestFingerprint: "mid-batch", TargetVersion: version.Version}, []store.AgentUpgradeItem{{NodeUUID: "n1", Phase: "queued"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	items, err := a.store.AgentUpgradeItems(run.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, %v", items, err)
	}
	if ok, err := a.store.UpdateAgentUpgradeItem(items[0].ID, []string{"queued"}, map[string]any{"phase": "transferring", "baseline_session_id": "s1", "started_at": now, "deadline_at": now.Add(time.Hour)}); err != nil || !ok {
		t.Fatalf("set transferring = %v, %v", ok, err)
	}
	return run.ID
}

func upgradePhase(t *testing.T, a *App, run uint) string {
	t.Helper()
	item, err := a.store.AgentUpgradeItem(run, "n1")
	if err != nil {
		t.Fatal(err)
	}
	return item.Phase
}

func waitUpgradePhase(t *testing.T, a *App, run uint, phase string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for upgradePhase(t, a, run) != phase {
		if time.Now().After(deadline) {
			t.Fatalf("upgrade = %s; want %s", upgradePhase(t, a, run), phase)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The agent upgrade loop runs under the same leader supervision as the
// controller (ADR 0090 decision 10): a member that is not the scheduling
// leader never starts it, so it never recovers or dispatches the leader's
// upgrades.
func TestAgentUpgradesDoNotRunOnAFollower(t *testing.T) {
	ha := &followerRuntime{recordingRuntime: &recordingRuntime{}, waited: make(chan struct{})}
	a := newMemberApp(t, ha)
	run := transferringUpgrade(t, a)
	_, cancel, done := runUntilBound(t, a)
	select {
	case <-ha.waited:
	case <-time.After(5 * time.Second):
		t.Fatal("the member runtime was not asked to run the controller")
	}
	time.Sleep(300 * time.Millisecond)
	if got := upgradePhase(t, a, run); got != "transferring" {
		t.Fatalf("a follower changed the leader's upgrade to %s", got)
	}
	cancel()
	if err := waitRun(t, done); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
}

// The leader runs the agent upgrade loop inside the run its supervision is
// given, and that run returns only once the loop has, when its context ends.
func TestAgentUpgradesRunInsideTheLeadersRun(t *testing.T) {
	ha := &leaderRuntime{recordingRuntime: &recordingRuntime{}, returned: make(chan struct{})}
	a := newMemberApp(t, ha)
	run := transferringUpgrade(t, a)
	_, cancel, done := runUntilBound(t, a)
	waitUpgradePhase(t, a, run, "observing_recovery")
	cancel()
	select {
	case <-ha.returned:
	case <-time.After(10 * time.Second):
		t.Fatal("the leader's run did not return after its context ended")
	}
	if err := waitRun(t, done); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
}

// A single server has no member runtime: it runs the agent upgrade loop
// directly, as before.
func TestAgentUpgradesRunOnASingleServer(t *testing.T) {
	a := newMemberApp(t, nil)
	run := transferringUpgrade(t, a)
	_, cancel, done := runUntilBound(t, a)
	waitUpgradePhase(t, a, run, "observing_recovery")
	cancel()
	if err := waitRun(t, done); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
}
