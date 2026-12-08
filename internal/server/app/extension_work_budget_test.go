package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// hostModule keeps the Host it is given.
type hostModule struct{ host *Host }

func (*hostModule) Name() string { return "work_reader" }

func (m *hostModule) Init(_ context.Context, h *Host) error {
	m.host = h
	return nil
}

// The recoverable instances of Host.NodeFleetWork are counted with the retry
// budget the controller recovers with, whoever set it: the default, the
// controller's own Retries().Set, or App.SetControllerRetryPolicy, before
// or after the first read.
//
//	go test ./internal/server/app -run TestTheRecoverableCountUsesTheControllersRetryBudget -v
func TestTheRecoverableCountUsesTheControllersRetryBudget(t *testing.T) {
	dir := t.TempDir()
	reader := &hostModule{}
	cfg := Config{Addr: "127.0.0.1:0", DataDir: dir, DBPath: filepath.Join(dir, "gpuworks.db"), AdminUser: "admin", AdminPassword: "gpuworks-test-password-2026",
		Extensions: Extensions{Modules: []Module{reader}}}
	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	if reader.host == nil {
		t.Fatal("the module got no Host")
	}

	node, _, err := a.store.CreateNodePending("budget-node")
	if err != nil {
		t.Fatal(err)
	}
	listed, _ := json.Marshal([]uint{node.ID})
	dep, err := createDeployment(a.store, &store.Deployment{Name: "budget", NodeID: node.ID, NodeIDs: string(listed), Replicas: 1, State: store.DeployActive})
	if err != nil {
		t.Fatal(err)
	}
	key := planning.DeploymentUnits(dep, nil, nil)[0].Key()
	launched := time.Now().Add(-time.Minute)
	failed := launched.Add(time.Second)
	if _, err := a.store.CreateInstance(&store.Instance{UUID: "budget-1", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstFailed,
		CreatedAt: launched, UpdatedAt: failed, FailedAt: &failed,
		ScheduleExpl: planning.NewScheduleRecord(planning.LaunchPlan{}, false, nil, &planning.UnitRecord{Key: key}).Encode()}); err != nil {
		t.Fatal(err)
	}

	recoverable := func() int {
		t.Helper()
		fleet, err := reader.host.NodeFleetWork(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range fleet {
			if w.ID == node.ID {
				return w.RecoverableInstances
			}
		}
		t.Fatalf("node %d is not in the fleet", node.ID)
		return 0
	}
	// One charged failure: within the default budget of planning.UnitAttempts.
	if got := recoverable(); got != 1 {
		t.Fatalf("with the default budget the node reads %d recoverable, want 1", got)
	}
	// The controller's own budget of 1 is spent by that failure.
	a.ctrl.Retries().Set(time.Second, 1)
	if got := recoverable(); got != 0 {
		t.Fatalf("with the controller's budget of 1 the node reads %d recoverable, want 0", got)
	}
	a.SetControllerRetryPolicy(time.Second, 2)
	if got := recoverable(); got != 1 {
		t.Fatalf("with SetControllerRetryPolicy's budget of 2 the node reads %d recoverable, want 1", got)
	}
}
