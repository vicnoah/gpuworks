package planning

import (
	"encoding/json"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// together is AwakeTogether over the node's instances, as card index:
// instance uuids.
func (r *targetsRig) together(t *testing.T) map[int][]string {
	t.Helper()
	insts, err := r.st.InstancesForNode(r.node.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int][]string{}
	for card, there := range AwakeTogether(insts) {
		if card.NodeID != r.node.ID {
			t.Fatalf("card %+v is not on the node", card)
		}
		for _, in := range there {
			out[card.Index] = append(out[card.Index], in.UUID)
		}
		slices.Sort(out[card.Index])
	}
	return out
}

// A card is overcommitted only when what it is charged, uncapped, is more
// than it holds; AwakeTogether names the cards where that may be so (two
// deployments charged awake), leaving out a sleep on its way down.
func TestACardChargedMoreThanItHoldsIsTold(t *testing.T) {
	r := newTargetsRig(t)
	a := r.deployment(t, "a", 1, true)
	b := r.deployment(t, "b", 1, true)
	r.instance(t, a, "a-1", "[0]", 0)
	r.instance(t, b, "b-1", "[0]", 1)
	overcommitted := func() bool { return GPUAllocations(r.st, r.node)[0].Overcommitted }
	if overcommitted() || len(r.together(t)) != 0 {
		t.Fatalf("one awake beside a sleeper: overcommitted %v, together %v; want neither", overcommitted(), r.together(t))
	}

	// b is woken: its wake in flight charges it in full (40 + 40 GiB on a
	// 48 GiB card).
	if err := r.st.OrderInstancesSleep(b.ID, []string{"b-1"}, 0, ""); err != nil {
		t.Fatal(err)
	}
	if !overcommitted() {
		t.Fatal("two 40 GiB claims charged in full on a 48 GiB card: want overcommitted")
	}
	if got := r.together(t); !slices.Equal(got[0], []string{"a-1", "b-1"}) || len(got) != 1 {
		t.Fatalf("together = %v, want card 0 with a-1 and b-1", got)
	}
	if alloc := GPUAllocations(r.st, r.node)[0]; alloc.AllocatedBytes != 48<<30 {
		t.Fatalf("allocated = %d, want it capped at the card's 48 GiB", alloc.AllocatedBytes)
	}

	// a is ordered to sleep and has not reported it: the ledger still
	// charges it in full, but it is on its way down.
	if err := r.st.OrderInstancesSleep(a.ID, []string{"a-1"}, 1, ""); err != nil {
		t.Fatal(err)
	}
	if !overcommitted() {
		t.Fatal("a sleep not landed keeps its full claim: want still overcommitted")
	}
	if got := r.together(t); len(got) != 0 {
		t.Fatalf("together = %v, want none: a's sleep is ordered", got)
	}
	if err := r.st.UpdateInstanceStatus(proto.InstanceStatus{UUID: "a-1", State: proto.InstRunning, SleepLevel: 1}); err != nil {
		t.Fatal(err)
	}
	if overcommitted() {
		t.Fatal("a's sleep landed: want the card within what it holds")
	}
}

// Deployments that fit together may all be awake: their card is named by
// AwakeTogether, but its ledger does not read overcommitted.
func TestDeploymentsThatFitTogetherAreNotOvercommitted(t *testing.T) {
	r := newTargetsRig(t)
	for _, name := range []string{"small-a", "small-b"} {
		dep := r.deployment(t, name, 1, true)
		spec, _ := json.Marshal(proto.InstanceDesiredState{UUID: name + "-1", DesiredState: "running", Sleepable: true, MemoryClaimBytes: 20 << 30})
		if _, err := r.st.CreateInstance(&store.Instance{UUID: name + "-1", DeploymentID: dep.ID, NodeID: r.node.ID, State: proto.InstRunning, GPUIndexes: "[0]", NNodes: 1, DesiredStateJSON: string(spec)}); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.together(t); len(got[0]) != 2 {
		t.Fatalf("together = %v, want card 0 with both", got)
	}
	if GPUAllocations(r.st, r.node)[0].Overcommitted {
		t.Fatal("two 20 GiB claims on a 48 GiB card: want not overcommitted")
	}
}
