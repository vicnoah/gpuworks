package app

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// retentionEvent is one event of deployment 1 created at, named by name.
func retentionEvent(t *testing.T, a *App, name string, at time.Time) {
	t.Helper()
	if err := a.store.DB().Create(&store.InstanceEvent{DeploymentID: 1, InstanceUUID: name, Kind: store.EventKindSchedule,
		Code: store.EventDeploymentUnschedulable, CreatedAt: at.UTC()}).Error; err != nil {
		t.Fatal(err)
	}
}

// keptEvents is the names of deployment 1's events still in the store.
func keptEvents(t *testing.T, a *App) []string {
	t.Helper()
	events, err := a.store.DeploymentEvents(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range events {
		out = append(out, ev.InstanceUUID)
	}
	slices.Sort(out)
	return out
}

// oneDayRetention keeps events for one day and bounds them by a size no
// test reaches, so only the age cutoff deletes.
func oneDayRetention(t *testing.T, a *App) {
	t.Helper()
	policy := a.store.DeploymentPolicy()
	policy.EventRetentionDays, policy.EventRetentionBytes = 1, 1<<40
	raw, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.SetSetting(store.SettingDeploymentPolicy, string(raw)); err != nil {
		t.Fatal(err)
	}
}

// The event retention sweep reads its cutoff from the wall clock of the
// member that leads, when its term begins (eventRetentionLoop). A leader
// whose clock is 300 s fast or slow moves the cutoff by exactly that much and
// deletes nothing else; a follower, whatever its clock, sweeps nothing.
// TestBusinessWorkerPlacements holds where event_retention is placed (a
// leader-only worker); the follower cases here hold the behaviour, that a
// follower's clock never reaches a cutoff, which a sweep started from a
// worker every member runs would break.
//
// The events sit one second either side of the cutoff a correct clock gives
// (the day before now) and of the cutoff the skewed clock gives. The second
// of margin covers the time between writing them and the sweep.
//
//	go test ./internal/server/app -count=1 -run '^TestEventRetentionCutoffFollowsTheLeadersClock$'
func TestEventRetentionCutoffFollowsTheLeadersClock(t *testing.T) {
	const skew = 300 * time.Second
	for _, tc := range []struct {
		name   string
		offset time.Duration
		leads  bool
		// gone is the events the sweep deletes.
		gone []string
	}{
		// The cutoff is 300 s later: the events up to a second before it go,
		// the one a second after a correct cutoff included.
		{name: "leader 300 s fast", offset: skew, leads: true, gone: []string{"correct-1s", "correct+1s", "skewed-1s"}},
		// The cutoff is 300 s earlier: only the event a second before it
		// goes; the one a second before a correct cutoff stays.
		{name: "leader 300 s slow", offset: -skew, leads: true, gone: []string{"skewed-1s"}},
		{name: "follower 300 s fast", offset: skew},
		{name: "follower 300 s slow", offset: -skew},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var a *App
			var started chan struct{}
			if tc.leads {
				ha := &leaderRuntime{recordingRuntime: &recordingRuntime{}, returned: make(chan struct{})}
				a = newMemberApp(t, ha)
			} else {
				ha := &followerRuntime{recordingRuntime: &recordingRuntime{}, waited: make(chan struct{})}
				started = ha.waited
				a = newMemberApp(t, ha)
			}
			oneDayRetention(t, a)
			now := time.Now()
			correct := now.AddDate(0, 0, -1)
			skewed := correct.Add(tc.offset)
			for name, at := range map[string]time.Time{
				"correct-1s": correct.Add(-time.Second), "correct+1s": correct.Add(time.Second),
				"skewed-1s": skewed.Add(-time.Second), "skewed+1s": skewed.Add(time.Second),
				"recent": now.Add(-time.Hour),
			} {
				retentionEvent(t, a, name, at)
			}
			all := keptEvents(t, a)
			a.eventRetentionClock = func() time.Time { return time.Now().Add(tc.offset) }
			_, cancel, done := runUntilBound(t, a)
			want := slices.DeleteFunc(slices.Clone(all), func(name string) bool { return slices.Contains(tc.gone, name) })
			if tc.leads {
				// The sweep runs once as the term begins; wait for its
				// deletions, then for anything more it would delete.
				deadline := time.Now().Add(10 * time.Second)
				for !slices.Equal(keptEvents(t, a), want) && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
				}
			} else {
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("the member runtime was not asked to run the leader's term")
				}
			}
			time.Sleep(200 * time.Millisecond)
			got := keptEvents(t, a)
			cancel()
			if err := waitRun(t, done); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("kept %v, want %v (cutoff %s, %s from a correct one)", got, want, skewed.Format(time.RFC3339), fmt.Sprint(tc.offset))
			}
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
