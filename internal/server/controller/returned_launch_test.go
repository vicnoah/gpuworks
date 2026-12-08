package controller

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// twoUnits is a deployment of two two-node replicas, nodes[0]+nodes[1] and
// nodes[2]+nodes[3], with nodes[4] and nodes[5] spare.
func (f *failoverFixture) twoUnits(t *testing.T, name string) *store.Deployment {
	t.Helper()
	nodeIDs, _ := json.Marshal([]uint{f.nodes[0].ID, f.nodes[1].ID, f.nodes[2].ID, f.nodes[3].ID})
	placement := fmt.Sprintf(`{"tp":2,"units":[{"node_uuid":%q,"followers":[{"node_uuid":%q}]},{"node_uuid":%q,"followers":[{"node_uuid":%q}]}]}`,
		f.nodes[0].UUID, f.nodes[1].UUID, f.nodes[2].UUID, f.nodes[3].UUID)
	dep, err := createTestDeployment(t, f.st, &store.Deployment{
		Name: name, ModelID: f.model.ID, NodeID: f.nodes[0].ID, NodeIDs: string(nodeIDs), ServedName: name, Engine: "vllm", State: "active",
		NNodes: 2, Replicas: 2, DistGroup: name + "-group", MasterPort: 29500, Placement: placement,
	})
	if err != nil {
		t.Fatal(err)
	}
	return dep
}

// startedOn reports whether an instance of the deployment claims cards on
// the node.
func startedOn(t *testing.T, st *store.Store, depID uint, node *store.Node) bool {
	t.Helper()
	insts, err := st.InstancesForDeployment(depID)
	if err != nil {
		t.Fatal(err)
	}
	for _, inst := range insts {
		if inst.NodeID == node.ID && proto.InstanceClaimsCards(inst.State, inst.Phase) {
			return true
		}
	}
	return false
}

// Two units taken back one after the other are both recoveries: the second
// undoing writes the deployment's row, but not what the first unit starts
// with, so the first still starts on its held node, as the second does.
//
//	go test ./internal/server/controller -run TestAnotherUnitTakenBackLeavesARecoveryAsItIs
func TestAnotherUnitTakenBackLeavesARecoveryAsItIs(t *testing.T) {
	const name = "recover_two_returned"
	f := newFailoverFixture(t, name, 6)
	dep := f.twoUnits(t, name)
	f.reconcile(t, dep.ID)
	f.reconcile(t, dep.ID)
	// One node at a time: each moves its rank to a spare of its own.
	for _, node := range []*store.Node{f.nodes[1], f.nodes[3]} {
		f.lose(t, node, 11*time.Minute)
		f.reconcile(t, dep.ID)
		f.reconcile(t, dep.ID)
	}
	if got := failoverUnits(t, f.st, dep.ID); len(got) != 2 || got[0][1] == f.nodes[1].UUID || got[1][1] == f.nodes[3].UUID {
		t.Fatalf("not moved: %v", got)
	}
	holdNodes(t, f.st, f.nodes[1].UUID, f.nodes[3].UUID)

	f.restore(t, f.nodes[1])
	f.reconcile(t, dep.ID)
	first := deploymentRow(t, f.st, dep.ID)
	if to := f.c.failover.returnedTo(first, "", 0); len(to) != 1 || to[1] != f.nodes[1].UUID {
		t.Fatalf("the first undoing is remembered as %v, want %s", to, f.nodes[1].UUID)
	}
	f.at = f.at.Add(time.Second)
	f.restore(t, f.nodes[3])
	f.reconcile(t, dep.ID)
	second := deploymentRow(t, f.st, dep.ID)
	if got := failoverUnits(t, f.st, dep.ID); got[0][1] != f.nodes[1].UUID || got[1][1] != f.nodes[3].UUID {
		t.Fatalf("the returning nodes did not take their ranks back: %v", got)
	}
	if !second.UpdatedAt.After(first.UpdatedAt) {
		t.Fatalf("the second undoing did not write the row: %v, then %v", first.UpdatedAt, second.UpdatedAt)
	}
	if to := f.c.failover.returnedTo(second, "", 0); len(to) != 1 || to[1] != f.nodes[1].UUID {
		t.Fatalf("after the second undoing the first is remembered as %v, want %s", to, f.nodes[1].UUID)
	}
	if to := f.c.failover.returnedTo(second, "", 1); len(to) != 1 || to[1] != f.nodes[3].UUID {
		t.Fatalf("the second undoing is remembered as %v, want %s", to, f.nodes[3].UUID)
	}
	f.settle(t, dep.ID, 6)
	for _, node := range []*store.Node{f.nodes[1], f.nodes[3]} {
		if !startedOn(t, f.st, dep.ID, node) {
			t.Fatalf("no rank started on held %s", node.UUID)
		}
	}
}

// A write of the deployment that does not change what a unit taken back
// starts with leaves its recovery as it is; an edit of its launch
// configuration ends it, and the unit's start on its held node is then new
// scheduling, refused.
//
//	go test ./internal/server/controller -run TestOnlyALaunchEditEndsTheRecoveryOfAUnitTakenBack
func TestOnlyALaunchEditEndsTheRecoveryOfAUnitTakenBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, st *store.Store, depID uint)
		ends  bool
	}{
		{name: "recover_returned_unrelated", write: func(t *testing.T, st *store.Store, depID uint) {
			if err := st.SetDeploymentRoutingPolicy(depID, deploy.PrefixAffinity); err != nil {
				t.Fatal(err)
			}
			if err := st.SetDeploymentHealthCheck(depID, true, 30); err != nil {
				t.Fatal(err)
			}
			if err := st.SetDeploymentTokenize(depID, false); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "recover_returned_launch_config", ends: true, write: func(t *testing.T, st *store.Store, depID uint) {
			if err := st.UpdateDeploymentLaunchConfig(depID, `{"max_model_len":8192}`, "", ""); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFailoverFixture(t, tc.name, 3)
			dep := movedOff(t, f, tc.name)
			holdNodes(t, f.st, f.nodes[1].UUID)
			f.restore(t, f.nodes[1])
			f.reconcile(t, dep.ID)
			if got := failoverUnits(t, f.st, dep.ID); got[0][1] != f.nodes[1].UUID {
				t.Fatalf("the returning node did not take its rank back: %v", got)
			}
			f.at = f.at.Add(time.Second)
			tc.write(t, f.st, dep.ID)
			f.settle(t, dep.ID, 4)
			if started := startedOn(t, f.st, dep.ID, f.nodes[1]); started == tc.ends {
				t.Fatalf("a rank started on held %s: %v, want %v", f.nodes[1].UUID, started, !tc.ends)
			}
			if !tc.ends {
				return
			}
			if to := f.c.failover.returnedTo(deploymentRow(t, f.st, dep.ID), "", 0); to != nil {
				t.Fatalf("an edited deployment still remembers the undoing: %v", to)
			}
			event, found, err := f.st.LatestScheduleEvent(dep.ID)
			if err != nil || !found || !strings.Contains(event.Data, scheduler.ReasonNodeCordoned) {
				t.Fatalf("latest scheduling event = %+v found=%v err=%v, want %s", event, found, err, scheduler.ReasonNodeCordoned)
			}
		})
	}
}

// Every column of a deployment's row is either one a unit's launch reads or
// one named, with its reason, as not: a new column fails here until it is
// placed in one of the two. Each launch column is copied.
//
//	go test ./internal/server/controller -run TestEveryDeploymentColumnIsClassifiedForAUnitTakenBack
func TestEveryDeploymentColumnIsClassifiedForAUnitTakenBack(t *testing.T) {
	launch := map[string]bool{}
	for _, field := range reflect.VisibleFields(reflect.TypeOf(launchColumns{})) {
		launch[field.Name] = true
		if _, both := notLaunchColumns[field.Name]; both {
			t.Errorf("%s is both a launch column and not one", field.Name)
		}
	}
	row := reflect.TypeOf(store.Deployment{})
	for _, field := range reflect.VisibleFields(row) {
		if !launch[field.Name] && notLaunchColumns[field.Name] == "" {
			t.Errorf("store.Deployment.%s is neither a launch column nor named in notLaunchColumns", field.Name)
		}
	}
	for name := range launch {
		field, ok := row.FieldByName(name)
		if !ok {
			t.Errorf("launch column %s is not a store.Deployment field", name)
			continue
		}
		var dep store.Deployment
		value := reflect.ValueOf(&dep).Elem().FieldByIndex(field.Index)
		switch value.Kind() {
		case reflect.String:
			value.SetString("changed")
		case reflect.Bool:
			value.SetBool(true)
		case reflect.Int, reflect.Int64:
			value.SetInt(7)
		case reflect.Uint:
			value.SetUint(7)
		default:
			t.Errorf("launch column %s has kind %s", name, value.Kind())
			continue
		}
		if launchColumnsOf(&dep) == launchColumnsOf(&store.Deployment{}) {
			t.Errorf("launchColumnsOf does not copy %s", name)
		}
	}
	for name := range notLaunchColumns {
		if _, ok := row.FieldByName(name); !ok {
			t.Errorf("notLaunchColumns names %s, which store.Deployment does not have", name)
		}
	}
}

// The placement's shape is what another unit's move leaves alone: the nodes
// of the units are not in it, their count, the cards, the degrees and the PD
// policies are.
//
//	go test ./internal/server/controller -run TestThePlacementShapeLeavesOutOnlyTheUnitsNodes
func TestThePlacementShapeLeavesOutOnlyTheUnitsNodes(t *testing.T) {
	shape := func(placement string) string {
		t.Helper()
		out, ok := placementShape(placement)
		if !ok {
			t.Fatalf("placementShape(%s) cannot read it", placement)
		}
		return out
	}
	const base = `{"tp":2,"units":[{"node_uuid":"a","followers":[{"node_uuid":"b"}]},{"node_uuid":"c","followers":[{"node_uuid":"d"}]}]}`
	if shape(base) != shape(`{"units":[{"node_uuid":"a","followers":[{"node_uuid":"b"}]},{"node_uuid":"c","followers":[{"node_uuid":"f"}]}],"tp":2}`) {
		t.Fatal("another unit's move changed the shape")
	}
	for _, edited := range []string{
		`{"tp":2,"gpus":[0],"units":[{"node_uuid":"a","followers":[{"node_uuid":"b"}]},{"node_uuid":"c","followers":[{"node_uuid":"d"}]}]}`,
		`{"tp":4,"units":[{"node_uuid":"a","followers":[{"node_uuid":"b"}]},{"node_uuid":"c","followers":[{"node_uuid":"d"}]}]}`,
		`{"tp":2,"units":[{"node_uuid":"a","followers":[{"node_uuid":"b"}]}]}`,
	} {
		if shape(edited) == shape(base) {
			t.Fatalf("%s has the shape of %s", edited, base)
		}
	}
	const pd = `{"pd":{"mode":"vllm-nixl","roles":{"prefill":{"tp":1,"units":[{"node_uuid":"a"}]},"decode":{"tp":1,"units":[{"node_uuid":"b"}]}}}}`
	if shape(pd) != shape(`{"pd":{"mode":"vllm-nixl","roles":{"prefill":{"tp":1,"units":[{"node_uuid":"c"}]},"decode":{"tp":1,"units":[{"node_uuid":"b"}]}}}}`) {
		t.Fatal("a PD unit's move changed the shape")
	}
	for _, edited := range []string{
		`{"pd":{"mode":"vllm-nixl","roles":{"prefill":{"tp":2,"units":[{"node_uuid":"a"}]},"decode":{"tp":1,"units":[{"node_uuid":"b"}]}}}}`,
		`{"pd":{"mode":"vllm-nixl","roles":{"prefill":{"tp":1,"units":[{"node_uuid":"a"},{"node_uuid":"c"}]},"decode":{"tp":1,"units":[{"node_uuid":"b"}]}}}}`,
		`{"pd":{"mode":"vllm-nixl","kv_load_failure":"fail","roles":{"prefill":{"tp":1,"units":[{"node_uuid":"a"}]},"decode":{"tp":1,"units":[{"node_uuid":"b"}]}}}}`,
	} {
		if shape(edited) == shape(pd) {
			t.Fatalf("%s has the shape of %s", edited, pd)
		}
	}
	if _, ok := placementShape(`{not json`); ok {
		t.Fatal("an unreadable placement has a shape")
	}
	launch := returnedLaunchOf(&store.Deployment{Placement: base}, planning.PDUnit{NodeUUID: "a", Followers: []planning.PDRank{{NodeUUID: "b"}}})
	if !launch.startsAsBefore(&store.Deployment{Placement: base}, planning.PDUnit{NodeUUID: "a", Followers: []planning.PDRank{{NodeUUID: "b"}}}) {
		t.Fatal("the unit as it was does not start as before")
	}
	if launch.startsAsBefore(&store.Deployment{Placement: base}, planning.PDUnit{NodeUUID: "a", Followers: []planning.PDRank{{NodeUUID: "b", GPUIndexes: []int{0}}}}) {
		t.Fatal("the unit pinned to other cards starts as before")
	}
	if returnedLaunchOf(&store.Deployment{Placement: `{not json`}, planning.PDUnit{}).startsAsBefore(&store.Deployment{Placement: `{not json`}, planning.PDUnit{}) {
		t.Fatal("an unreadable placement starts as before")
	}
}
