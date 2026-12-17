package store

import (
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// newNamedTestStore is a store on its own in-memory database, name telling
// it apart from the test's other ones (newTestStore gives a test one
// database however many times it is called).
func newNamedTestStore(t *testing.T, name string) *Store {
	t.Helper()
	s, err := Open(memdb.DSN(t, t.Name()+"-"+name), bus.New())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// instancesOnCards seeds n running instances of dep on node, each on a card
// and reading one model file, so deleting them writes an INSTANCE_REMOVED
// event and removes a model-file read for each.
func instancesOnCards(t *testing.T, st *Store, dep *Deployment, node *Node, prefix string, n int) {
	t.Helper()
	for i := range n {
		inst, err := st.CreateInstance(&Instance{UUID: fmt.Sprintf("%s-%d", prefix, i), DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning, GPUIndexes: fmt.Sprintf("[%d]", i%8)})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.DB().Create(&InstanceModelFile{InstanceID: inst.ID, ModelID: 1, ModelFileID: uint(i + 1), HostPath: "/models/x"}).Error; err != nil {
			t.Fatal(err)
		}
	}
}

// Deleting a deployment with forty instances runs the statements deleting
// one with one instance does (ADR 0138 decision 1): the instances go through
// deleteInstancesTx once for the set. Each instance that held a card still
// leaves its INSTANCE_REMOVED event, and its model-file reads go with it.
//
//	go test -tags tenantguard -count=1 -run '^TestDeletingADeploymentRunsNoStatementPerInstance$' ./internal/server/store/
func TestDeletingADeploymentRunsNoStatementPerInstance(t *testing.T) {
	deleteWith := func(n int) int {
		st := newNamedTestStore(t, fmt.Sprint(n))
		node, err := st.RegisterNode("set-node", HashToken("set"), "set-node")
		if err != nil {
			t.Fatal(err)
		}
		dep, err := st.CreateDeployment(&Deployment{Name: "set", ServedName: "set", NodeID: node.ID, State: DeployDeleting})
		if err != nil {
			t.Fatal(err)
		}
		instancesOnCards(t, st, dep, node, "set", n)
		log := logStatements(t, st)
		log.start()
		if err := st.DeleteDeployment(dep.ID); err != nil {
			t.Fatal(err)
		}
		runs := log.stop()
		var left, reads int64
		st.DB().Model(&Instance{}).Where("deployment_id = ?", dep.ID).Count(&left)
		st.DB().Model(&InstanceModelFile{}).Count(&reads)
		if left != 0 || reads != 0 {
			t.Fatalf("%d instances: %d rows and %d model-file reads left", n, left, reads)
		}
		var removed []InstanceEvent
		if err := st.DB().Where("kind = ? AND code = ?", EventKindResidency, EventInstanceRemoved).Order("instance_uuid").Find(&removed).Error; err != nil {
			t.Fatal(err)
		}
		if len(removed) != n {
			t.Fatalf("%d instances left %d INSTANCE_REMOVED events", n, len(removed))
		}
		for _, ev := range removed {
			if ev.DeploymentID != dep.ID || !strings.HasPrefix(ev.InstanceUUID, "set-") || !strings.Contains(ev.Data, fmt.Sprintf(`"node_id":%d`, node.ID)) {
				t.Fatalf("event %+v does not say where its instance sat", ev)
			}
		}
		return len(runs)
	}
	one, forty := deleteWith(1), deleteWith(40)
	if one != forty {
		t.Fatalf("deleting a deployment ran %d statements with one instance and %d with forty: some statement runs per instance", one, forty)
	}
}

// The instances of deployments in two tenants go in one set: each
// INSTANCE_REMOVED event is written in its deployment's tenant, through
// that tenant's handle, and an id that is not there is skipped.
//
//	go test -tags tenantguard -count=1 -run '^TestDeletingInstancesOfTwoTenantsWritesEachEventInItsTenant$' ./internal/server/store/
func TestDeletingInstancesOfTwoTenantsWritesEachEventInItsTenant(t *testing.T) {
	st, first, second, mine, theirs := twoTenantDeployments(t)
	node, err := st.RegisterNode("two-tenants", HashToken("two"), "two-tenants")
	if err != nil {
		t.Fatal(err)
	}
	instancesOnCards(t, st, mine, node, "mine-card", 2)
	instancesOnCards(t, st, theirs, node, "theirs-card", 3)
	var ids []uint
	if err := st.DB().Model(&Instance{}).Where("uuid LIKE ?", "%-card-%").Order("id").Pluck("id", &ids).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Transaction(func(tx *gorm.DB) error {
		insts, removed, err := deleteInstancesTx(tx, append(ids, 999999))
		if err != nil {
			return err
		}
		if len(insts) != 5 || len(removed) != 5 {
			t.Fatalf("deleted %d instances with %d events, want 5 and 5 (an unknown id is skipped)", len(insts), len(removed))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		handle *TenantStore
		uuid   string
	}{{first, "mine-card-1"}, {second, "theirs-card-2"}} {
		evs, err := c.handle.InstanceTimeline(c.uuid, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, ev := range evs {
			found = found || ev.Code == EventInstanceRemoved
		}
		if !found {
			t.Fatalf("the timeline of %s in its tenant = %+v, want its INSTANCE_REMOVED event", c.uuid, evs)
		}
	}
	if evs, err := first.InstanceTimeline("theirs-card-0", 0, 0); err != nil || len(evs) != 0 {
		t.Fatalf("the default tenant reads tenant 2's removed instance: %+v (%v)", evs, err)
	}
}
