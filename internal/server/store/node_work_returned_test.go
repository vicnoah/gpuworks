package store

import (
	"context"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// A rank the controller moved back to its returning node counts on that
// node as recoverable work while the controller says it is returned
// (RecoveryRule.Returned), although the node holds no instance of it: once
// for each deployment and node, only for an active deployment and a node
// that exists, and not on top of the deployment's own recoverable failures
// on that node (the controller recovers the unit from the failure then).
// Both the fleet read and the busy set count it, and a deployment with no
// failed leader is counted too. A rule without Returned counts none.
func TestReturnedRanksCountOnTheNodeTheyWereMovedBackTo(t *testing.T) {
	s := newTestStore(t)
	back := newHoldNode(t, s, "returned-back").row()
	twice := newHoldNode(t, s, "returned-twice").row()
	failedOn := newHoldNode(t, s, "returned-failed").row()
	idle := newHoldNode(t, s, "returned-idle").row()
	moved := recoveryDeployment(t, s, "returned-moved", DeployActive, back.ID, twice.ID)
	other := recoveryDeployment(t, s, "returned-other", DeployActive, twice.ID)
	stopped := recoveryDeployment(t, s, "returned-stopped", DeployStopped, idle.ID)
	failing := recoveryDeployment(t, s, "returned-failing", DeployActive, failedOn.ID)
	recoveryInstance(t, s, failing, failedOn.ID, "returned-failing-leader", proto.InstFailed, false)

	var returned []ReturnedRank
	rule := RecoveryRule{
		Count: func(rows RecoveryRows, _ int) map[uint]int {
			out := map[uint]int{}
			for _, inst := range rows.Instances {
				if inst.State == proto.InstFailed && !inst.Headless {
					out[inst.NodeID]++
				}
			}
			return out
		},
		Attempts: func() int { return 3 },
		Returned: func() []ReturnedRank { return returned },
	}
	recovery := NewRecoveryCounts(rule, time.Hour)
	read := func(what string, want map[uint]int) {
		t.Helper()
		fleet, err := s.NodeFleetWork(context.Background(), recovery)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range fleet {
			if w.RecoverableInstances != want[w.ID] {
				t.Fatalf("%s: node %d reads %d recoverable, want %d", what, w.ID, w.RecoverableInstances, want[w.ID])
			}
		}
		busy, err := s.busyNodes(context.Background(), recovery)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range fleet {
			if busy[w.ID] != (want[w.ID] > 0) {
				t.Fatalf("%s: node %d busy %v, want %v", what, w.ID, busy[w.ID], want[w.ID] > 0)
			}
		}
	}
	read("nothing returned", map[uint]int{failedOn.ID: 1})

	returned = []ReturnedRank{
		{DeploymentID: moved.ID, NodeUUID: back.UUID},
		{DeploymentID: moved.ID, NodeUUID: back.UUID}, // two ranks of the deployment on one node
		{DeploymentID: moved.ID, NodeUUID: twice.UUID},
		{DeploymentID: other.ID, NodeUUID: twice.UUID},
		{DeploymentID: stopped.ID, NodeUUID: idle.UUID},
		{DeploymentID: moved.ID, NodeUUID: "no-such-node"},
		{DeploymentID: 9999, NodeUUID: idle.UUID},
		{DeploymentID: failing.ID, NodeUUID: failedOn.UUID},
	}
	read("returned ranks", map[uint]int{back.ID: 1, twice.ID: 2, failedOn.ID: 1})

	returned = nil
	read("the units started", map[uint]int{failedOn.ID: 1})

	rule.Returned = nil
	recovery = NewRecoveryCounts(rule, time.Hour)
	returned = []ReturnedRank{{DeploymentID: moved.ID, NodeUUID: back.UUID}}
	read("a rule without Returned", map[uint]int{failedOn.ID: 1})
}
