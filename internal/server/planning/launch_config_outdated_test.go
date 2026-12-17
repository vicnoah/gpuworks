package planning

import (
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// An instance created before the launch configuration last changed runs the
// earlier configuration, whatever it is doing, until it is being retired.
func TestLaunchConfigOutdated(t *testing.T) {
	changed := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	before, after := changed.Add(-time.Minute), changed.Add(time.Minute)
	dep := &store.Deployment{LaunchConfigChangedAt: &changed}
	for _, tc := range []struct {
		name    string
		dep     *store.Deployment
		created time.Time
		state   string
		want    bool
	}{
		{"no change recorded", &store.Deployment{}, before, proto.InstRunning, false},
		{"running, created before", dep, before, proto.InstRunning, true},
		{"running, created after", dep, after, proto.InstRunning, false},
		{"created at the change", dep, changed, proto.InstRunning, false},
		{"failed, retried in place", dep, before, proto.InstFailed, true},
		{"starting", dep, before, proto.InstStarting, true},
		{"draining", dep, before, proto.InstDraining, false},
		{"pending removal", dep, before, proto.InstPendingRemoval, false},
		{"removing", dep, before, proto.InstRemoving, false},
		// A retired row the agent confirmed stopped, before the controller
		// deletes it: still on its way out (GWKS-881).
		{"stopped, its removal confirmed", dep, before, proto.InstStopped, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := &store.Instance{CreatedAt: tc.created, State: tc.state}
			if got := LaunchConfigOutdated(tc.dep, inst); got != tc.want {
				t.Fatalf("outdated = %v, want %v", got, tc.want)
			}
		})
	}
	insts := []store.Instance{
		{CreatedAt: before, State: proto.InstRunning},
		{CreatedAt: before, State: proto.InstRemoving},
		{CreatedAt: after, State: proto.InstRunning},
		{CreatedAt: before, State: proto.InstFailed},
		{CreatedAt: before, State: proto.InstStopped},
	}
	if n := OutdatedInstances(dep, insts); n != 2 {
		t.Fatalf("outdated instances = %d, want 2", n)
	}
	if n := OutdatedInstances(&store.Deployment{}, insts); n != 0 {
		t.Fatalf("outdated instances without a recorded change = %d, want 0", n)
	}
}
