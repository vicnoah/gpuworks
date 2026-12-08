package api

import (
	"errors"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// The scheduling automation picks the nodes of an automatically placed
// multi-node deployment's new replica: that is a placement of its leadership
// term, so once another member's term has begun it writes nothing and is
// refused as a stale generation (ADR 0109 decision 2, GWKS-785). An operator's
// request through the same scaling is a business write and still commits.
//
//	go test ./internal/server/api -count=1 -run '^TestTheAutomationsScaleIsAPlacementOfItsTerm$'
func TestTheAutomationsScaleIsAPlacementOfItsTerm(t *testing.T) {
	r := newAutoRig(t, 4)
	if err := r.st.BeginSchedulingLeadership(t.Context()); err != nil {
		t.Fatal(err)
	}
	dep := r.mustCreate(t, r.multiBody("term-scaled", ""))
	automation := (&apiHandlers{d: Deps{Store: r.st}}).scaling()
	automation.Scheduling = true
	if err := automation.ScaleScheduled(dep.ID, "", 2); err != nil {
		t.Fatalf("the current term's scale: %v", err)
	}
	if nodes := r.deploymentNodes(t, dep.ID); len(nodes) != 2 {
		t.Fatalf("replicas after the current term's scale = %v", nodes)
	}
	if err := automation.ScaleScheduled(dep.ID, "", 1); err != nil {
		t.Fatalf("the current term's shrink: %v", err)
	}

	other, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if err := other.BeginSchedulingLeadership(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := r.deploymentNodes(t, dep.ID)
	err = automation.ScaleScheduled(dep.ID, "", 2)
	if !errors.Is(err, store.ErrStaleSchedulingGeneration) {
		t.Fatalf("a superseded term's scale = %v, want it refused as a stale scheduling generation", err)
	}
	if after := r.deploymentNodes(t, dep.ID); !slices.EqualFunc(after, before, slices.Equal) {
		t.Fatalf("replicas after the refused scale = %v, want %v", after, before)
	}
	if stored := r.storedDeployment(t, dep.ID); stored.Replicas != 1 {
		t.Fatalf("replica count after the refused scale = %d, want 1", stored.Replicas)
	}

	operator := (&apiHandlers{d: Deps{Store: r.st}}).scaling()
	if err := operator.ScaleScheduled(dep.ID, "", 2); err != nil {
		t.Fatalf("an operator's scale through the same path: %v", err)
	}
	if nodes := r.deploymentNodes(t, dep.ID); len(nodes) != 2 {
		t.Fatalf("replicas after the operator's scale = %v", nodes)
	}
}

// The same for a PD deployment's role: the automation's grow writes the
// placement in its term's scheduling transaction, and a superseded term's is
// refused with the placement as it was.
//
//	go test ./internal/server/api -count=1 -run '^TestTheAutomationsPDRoleScaleIsAPlacementOfItsTerm$'
func TestTheAutomationsPDRoleScaleIsAPlacementOfItsTerm(t *testing.T) {
	r := newAutoRig(t, 3)
	if err := r.st.BeginSchedulingLeadership(t.Context()); err != nil {
		t.Fatal(err)
	}
	pd := r.mustCreate(t, r.pdAutoBody("pd-term", `{}`, `{}`, ""))
	automation := (&apiHandlers{d: Deps{Store: r.st}}).scaling()
	automation.Scheduling = true
	if err := automation.ScaleScheduled(pd.ID, "prefill", 2); err != nil {
		t.Fatalf("the current term's PD scale: %v", err)
	}
	if n := len(pdNodes(t, r.deploymentView(t, pd.ID), "prefill")); n != 2 {
		t.Fatalf("prefill units after the current term's scale = %d", n)
	}

	other, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if err := other.BeginSchedulingLeadership(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := r.storedDeployment(t, pd.ID).Placement
	if err := automation.ScaleScheduled(pd.ID, "prefill", 3); !errors.Is(err, store.ErrStaleSchedulingGeneration) {
		t.Fatalf("a superseded term's PD scale = %v, want it refused as a stale scheduling generation", err)
	}
	if after := r.storedDeployment(t, pd.ID).Placement; after != before {
		t.Fatalf("placement after the refused scale = %s, want %s", after, before)
	}
}

// A single-node deployment's count from the automation is a decision of its
// term too: a superseded term's order changes nothing, while an operator's
// count still commits.
//
//	go test ./internal/server/api -count=1 -run '^TestTheAutomationsReplicaCountIsADecisionOfItsTerm$'
func TestTheAutomationsReplicaCountIsADecisionOfItsTerm(t *testing.T) {
	rig := newScheduleRig(t)
	if err := rig.st.BeginSchedulingLeadership(t.Context()); err != nil {
		t.Fatal(err)
	}
	automation := (&apiHandlers{d: Deps{Store: rig.st}}).scaling()
	automation.Scheduling = true
	if err := automation.ScaleScheduled(rig.plain.ID, "", 3); err != nil {
		t.Fatalf("the current term's count: %v", err)
	}
	other, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if err := other.BeginSchedulingLeadership(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := automation.ScaleScheduled(rig.plain.ID, "", 5); !errors.Is(err, store.ErrStaleSchedulingGeneration) {
		t.Fatalf("a superseded term's count = %v, want it refused as a stale scheduling generation", err)
	}
	if got, _ := rig.st.GetDeployment(rig.plain.ID); got.Replicas != 3 {
		t.Fatalf("replicas after the refused count = %d, want 3", got.Replicas)
	}
	operator := (&apiHandlers{d: Deps{Store: rig.st}}).scaling()
	if err := operator.ScaleScheduled(rig.plain.ID, "", 5); err != nil {
		t.Fatalf("an operator's count: %v", err)
	}
	if got, _ := rig.st.GetDeployment(rig.plain.ID); got.Replicas != 5 {
		t.Fatalf("replicas after the operator's count = %d, want 5", got.Replicas)
	}
}
