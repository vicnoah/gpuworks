package controller

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// A deployment deleted while its node has no runtime (ADR 0097) waits, as
// every removal does, for the agent to confirm the container is gone; the
// agent cannot check, so it answers each push as still removing with the
// reason, and the reason is what the instance shows, not a bare "removal
// pending". The deployment row stays until a real confirmation.
func TestARemovalOnANodeWithoutItsRuntimeWaitsWithTheReason(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "controller_removal_without_runtime"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node, err := st.RegisterNode("no-runtime-node", store.HashToken("no-runtime-token"), "kube-gpu-node")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{NodeID: node.ID, State: store.DeployDeleting})
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(proto.InstanceDesiredState{UUID: "behind-the-api", DesiredState: "running"})
	if _, err := st.CreateInstance(&store.Instance{UUID: "behind-the-api", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstPending, DesiredStateJSON: string(spec)}); err != nil {
		t.Fatal(err)
	}
	hub := &distributedTestHub{online: map[string]bool{"no-runtime-node": true}, updates: map[string][]proto.StateUpdate{}}
	c := New(st, hub, nil)
	ctx := context.Background()
	if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
		t.Fatal(err)
	}
	if pushes := hub.updates[node.UUID]; len(pushes) == 0 || len(pushes[len(pushes)-1].RemovedInstances) != 1 {
		t.Fatalf("pushes = %+v, want the removal pushed", pushes)
	}
	// The agent's answer (runtime_missing.go answerWithoutRuntime).
	failure := proto.RuntimeFailure{Code: proto.ErrorContainerRuntimeUnavailable, Runtime: "kube", Detail: "read the agent's node: connection refused"}
	if err := st.UpdateInstanceStatusFromNode(node.ID, proto.InstanceStatus{UUID: "behind-the-api", State: proto.InstRemoving, RuntimeFailure: &failure,
		Message: "removal pending: the kube container runtime is unavailable: read the agent's node: connection refused"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
			t.Fatal(err)
		}
	}
	inst, err := st.InstanceByUUID("behind-the-api")
	if err != nil {
		t.Fatal(err)
	}
	got := inst.Failure()
	if inst.State != proto.InstRemoving || got == nil || got.Code != proto.ErrorContainerRuntimeUnavailable || got.Runtime != "kube" ||
		!strings.Contains(inst.Message, "container runtime is unavailable") {
		t.Fatalf("instance = %s %q failure %+v, want removing with the runtime's reason", inst.State, inst.Message, got)
	}
	if _, err := st.GetDeployment(dep.ID); err != nil {
		t.Fatalf("the deployment went without a confirmation: %v", err)
	}
	if pushes := hub.updates[node.UUID]; len(pushes) < 3 {
		t.Fatalf("pushes = %d, want the removal pushed again each round", len(pushes))
	}
}
