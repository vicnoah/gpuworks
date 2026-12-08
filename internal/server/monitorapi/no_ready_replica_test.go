package monitorapi

import (
	"context"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/monitor"
)

// TestNoReadyReplicaFollowsTheDeploymentState pins which deployments the
// service page warns about: one that should serve (replicas desired, not
// asleep or stopped, the state its list row shows) and has no ready replica.
// A deployment the gateway refuses for sleep, a stopped one whose replica
// count is still set, and one with no replica desired are not warned about.
func TestNoReadyReplicaFollowsTheDeploymentState(t *testing.T) {
	cases := []struct {
		name    string
		state   string
		desired int
		ready   int
		want    bool
	}{
		{"starting with none ready", "starting", 1, 0, true},
		{"pending with none ready", "pending", 2, 0, true},
		{"failed", "failed", 1, 0, true},
		{"node offline", "offline", 1, 0, true},
		{"running with a ready replica", "running", 2, 1, false},
		{"asleep", "asleep", 1, 0, false},
		{"sleeping", "sleeping", 1, 0, false},
		{"stopped with replicas still set", "stopped", 1, 0, false},
		{"being deleted", "deleting", 1, 0, false},
		{"no replica desired", "starting", 0, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ready := tc.ready
			inv := monitor.Inventory{
				Deployments: []monitor.DeploymentRef{{ID: 7, Name: "svc", State: tc.state, ReplicasDesired: tc.desired, ReplicasReady: &ready}},
			}
			svc := New(Deps{TSDB: newTestStore(t), Inventory: inventoryFunc(inv), Now: func() time.Time { return baseTime }})
			out, err := svc.Deployment(context.Background(), 7, time.Hour)
			if err != nil {
				t.Fatalf("Deployment: %v", err)
			}
			if out.Deployment.NoReadyReplica != tc.want {
				t.Fatalf("no_ready_replica = %v, want %v (state %q, %d/%d ready)", out.Deployment.NoReadyReplica, tc.want, tc.state, tc.ready, tc.desired)
			}
		})
	}
}
