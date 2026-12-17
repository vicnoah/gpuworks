package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// eventNodeFixture is one deployment with an instance on each of two nodes.
type eventNodeFixture struct {
	s        *Store
	nodeA    *Node
	nodeB    *Node
	dep      *Deployment
	onA, onB *Instance
}

func newEventNodeFixture(t *testing.T) eventNodeFixture {
	t.Helper()
	s := newTestStore(t)
	nodeA, err := s.RegisterNode("node-a-uuid", HashToken("a"), "host-a")
	if err != nil {
		t.Fatal(err)
	}
	nodeB, err := s.RegisterNode("node-b-uuid", HashToken("b"), "host-b")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := s.CreateDeployment(&Deployment{ModelID: 1, NodeID: nodeA.ID, State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	onA, err := s.CreateInstance(&Instance{UUID: "inst-on-a", DeploymentID: dep.ID, NodeID: nodeA.ID, State: proto.InstPending})
	if err != nil {
		t.Fatal(err)
	}
	onB, err := s.CreateInstance(&Instance{UUID: "inst-on-b", DeploymentID: dep.ID, NodeID: nodeB.ID, State: proto.InstPending})
	if err != nil {
		t.Fatal(err)
	}
	return eventNodeFixture{s: s, nodeA: nodeA, nodeB: nodeB, dep: dep, onA: onA, onB: onB}
}

// rows is the deployment's entries, oldest first.
func (f eventNodeFixture) rows(t *testing.T) []InstanceEvent {
	t.Helper()
	var rows []InstanceEvent
	if err := f.s.DB().Where("deployment_id = ?", f.dep.ID).Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

// Every way an instance entry is written records the node its instance is on;
// a deployment's own entry records none (GWKS-733).
func TestInstanceEventsRecordTheirNode(t *testing.T) {
	f := newEventNodeFixture(t)
	f.s.AddInstanceEventCode(f.onA, EventKindLifecycle, EventReplicaRebuilt, map[string]any{"replica": 1})
	if err := f.s.UpdateInstanceStatus(proto.InstanceStatus{UUID: f.onB.UUID, State: proto.InstRunning}); err != nil {
		t.Fatal(err)
	}
	f.s.AddDeploymentEventCode(f.dep.TenantID, f.dep.ID, EventKindLifecycle, EventReplicaRebuilt, map[string]any{"replica": 2})

	want := map[string]string{f.onA.UUID: f.nodeA.UUID, f.onB.UUID: f.nodeB.UUID}
	var instanceRows, deploymentRows int
	for _, row := range f.rows(t) {
		if row.InstanceID == 0 {
			deploymentRows++
			if row.NodeUUID != "" {
				t.Fatalf("deployment entry %+v names a node", row)
			}
			continue
		}
		instanceRows++
		if row.NodeUUID != want[row.InstanceUUID] {
			t.Fatalf("entry %d (%s) node = %q, want %q", row.ID, row.Code, row.NodeUUID, want[row.InstanceUUID])
		}
	}
	// Two creations, the rebuilt entry, the status update.
	if instanceRows != 4 || deploymentRows != 1 {
		t.Fatalf("instance rows = %d, deployment rows = %d, want 4 and 1", instanceRows, deploymentRows)
	}

	// The timeline reads the column back.
	page, err := f.s.DeploymentTimeline(f.dep.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range page {
		if ev.InstanceUUID != "" && ev.NodeUUID != want[ev.InstanceUUID] {
			t.Fatalf("timeline entry %+v node = %q, want %q", ev, ev.NodeUUID, want[ev.InstanceUUID])
		}
	}
}

// An instance created through the scheduling transaction records its node on
// its creation entry too: that path builds its own entry, apart from
// createInstance.
func TestScheduledInstanceCreationRecordsItsNode(t *testing.T) {
	f := newEventNodeFixture(t)
	if err := f.s.WithSchedulingTx(t.Context(), func(tx *SchedulingTx) error {
		return tx.CreateInstance(&Instance{UUID: "scheduled-on-b", DeploymentID: f.dep.ID, NodeID: f.nodeB.ID})
	}); err != nil {
		t.Fatal(err)
	}
	var row InstanceEvent
	if err := f.s.DB().Where("instance_uuid = ? AND code = ?", "scheduled-on-b", instanceEventCreated).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.NodeUUID != f.nodeB.UUID {
		t.Fatalf("creation entry node = %q, want %q", row.NodeUUID, f.nodeB.UUID)
	}
}

// An entry written for an instance whose row is already gone still records
// the node the caller's instance names: the node is read by its own key, not
// through the instance row.
func TestInstanceEventOfARemovedInstanceRecordsItsNode(t *testing.T) {
	f := newEventNodeFixture(t)
	gone := &Instance{ID: 99999, UUID: "removed-instance", DeploymentID: f.dep.ID, NodeID: f.nodeA.ID}
	f.s.AddInstanceEventCode(gone, EventKindLifecycle, EventReplicaRebuilt, map[string]any{"replica": 3})
	var row InstanceEvent
	if err := f.s.DB().Where("instance_uuid = ?", gone.UUID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.NodeUUID != f.nodeA.UUID {
		t.Fatalf("entry node = %q, want %q", row.NodeUUID, f.nodeA.UUID)
	}
}

// Deleting an instance that held cards writes its INSTANCE_REMOVED entry
// with the node it sat on, and the entry still names that node once the
// instance row is gone - when no live row is left to fill it from.
func TestRemovedInstanceEntryNamesItsNode(t *testing.T) {
	f := newEventNodeFixture(t)
	held, err := f.s.CreateInstance(&Instance{UUID: "held-cards", DeploymentID: f.dep.ID, NodeID: f.nodeB.ID, State: proto.InstRunning, GPUIndexes: "[0,1]"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.DeleteInstance(held.UUID); err != nil {
		t.Fatal(err)
	}
	var rows []InstanceEvent
	if err := f.s.DB().Where("instance_uuid = ? AND code = ?", held.UUID, EventInstanceRemoved).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].NodeUUID != f.nodeB.UUID {
		t.Fatalf("removal entries = %+v, want one naming %q", rows, f.nodeB.UUID)
	}
	var live int64
	if err := f.s.DB().Model(&Instance{}).Where("uuid = ?", held.UUID).Count(&live).Error; err != nil || live != 0 {
		t.Fatalf("instance row still there: %d, %v", live, err)
	}
	got, err := f.s.EventNodes(rows)
	if err != nil {
		t.Fatal(err)
	}
	if want := (NodeRef{UUID: f.nodeB.UUID, Name: "host-b"}); got[0] != want {
		t.Fatalf("removal entry node = %+v, want %+v", got[0], want)
	}
}

// EventNodes names what each entry recorded, fills an older entry from its
// live instance, names a deleted node by the name it left, and leaves an
// older entry of a deleted instance empty rather than guessing.
func TestEventNodesNamesRecordedAndOlderEntries(t *testing.T) {
	f := newEventNodeFixture(t)
	if err := f.s.DB().Model(&Node{}).Where("id = ?", f.nodeA.ID).Update("name", "gpu-a").Error; err != nil {
		t.Fatal(err)
	}
	evs := []InstanceEvent{
		{ID: 1, InstanceUUID: f.onA.UUID, NodeUUID: f.nodeA.UUID},
		{ID: 2, InstanceUUID: f.onB.UUID},         // written before the column: filled from the live instance
		{ID: 3, InstanceUUID: "deleted-instance"}, // its instance is gone: no node
		{ID: 4, InstanceUUID: "gone", NodeUUID: "deleted-node-uuid"},
		{ID: 5, NodeUUID: "never-known-uuid"},
		{ID: 6}, // the deployment's own entry
	}
	if err := rememberDeletedNodes(f.s.DB(), []Node{{UUID: "deleted-node-uuid", Name: "old-box"}}, f.dep.CreatedAt); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.EventNodes(evs)
	if err != nil {
		t.Fatal(err)
	}
	want := []NodeRef{
		{UUID: f.nodeA.UUID, Name: "gpu-a"},
		{UUID: f.nodeB.UUID, Name: "host-b"},
		{},
		{UUID: "deleted-node-uuid", Name: "old-box"},
		{UUID: "never-known-uuid"},
		{},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d refs, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entry %d node = %+v, want %+v", evs[i].ID, got[i], want[i])
		}
	}
	if empty, err := f.s.EventNodes(nil); err != nil || len(empty) != 0 {
		t.Fatalf("no entries = %+v, %v", empty, err)
	}
}

// The deployment timeline page reads by the (deployment_id, id) index; the
// extra column changes nothing about the plan, which is the same as before it
// (the temp B-tree orders one deployment's folded entries, never the table).
// The node lookup a page adds reads nodes and instances by their unique
// indexes only, and the write-side lookup is one primary-key read of nodes.
func TestDeploymentTimelineAndEventNodePlans(t *testing.T) {
	f := newEventNodeFixture(t)
	explain := func(query string, args ...any) string {
		t.Helper()
		var plan []struct{ Detail string }
		if err := f.s.DB().Raw("EXPLAIN QUERY PLAN "+query, args...).Scan(&plan).Error; err != nil {
			t.Fatal(err)
		}
		var text []string
		for _, row := range plan {
			text = append(text, row.Detail)
		}
		return strings.Join(text, " | ")
	}
	timeline := explain(strings.Replace(eventTimelineQuery, "%s", "deployment_id = ?", 1), f.dep.ID, 0, 0, 100)
	t.Logf("deployment timeline: %s", timeline)
	if !strings.Contains(timeline, "SEARCH instance_events USING INDEX idx_instance_events_deployment_id_id (deployment_id=?)") {
		t.Errorf("deployment timeline does not read by the deployment index: %s", timeline)
	}
	if strings.Contains(timeline, "SCAN instance_events") {
		t.Errorf("deployment timeline scans the table: %s", timeline)
	}
	refs := explain(eventNodeRefsQuery, []string{"n1"}, []string{"i1"})
	t.Logf("event node refs: %s", refs)
	for _, want := range []string{"idx_nodes_uuid", "idx_instances_uuid"} {
		if !strings.Contains(refs, want) {
			t.Errorf("event node lookup does not use %s: %s", want, refs)
		}
	}
	stamp := explain(nodeUUIDByIDQuery, f.nodeA.ID)
	t.Logf("write stamp: %s", stamp)
	if strings.Count(stamp, "USING INTEGER PRIMARY KEY") != 1 || strings.Contains(stamp, "SCAN") {
		t.Errorf("the write-side node lookup is not one primary-key read: %s", stamp)
	}
}

func TestInstanceEventNodeUUIDMigration(t *testing.T) {
	open := func(name string) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(memdb.DSN(t, name)), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.AutoMigrate(&SchemaMigration{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`CREATE TABLE instance_events (id INTEGER PRIMARY KEY, instance_id INTEGER, instance_uuid TEXT, deployment_id INTEGER, kind TEXT, code TEXT, message TEXT, data TEXT, created_at DATETIME)`).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`INSERT INTO instance_events (id, instance_id, instance_uuid, deployment_id, kind, code, data, created_at) VALUES (1, 4, 'inst-old', 9, 'state', 'INSTANCE_CREATED', '{"state":"pending"}', '2026-12-01 00:00:00')`).Error; err != nil {
			t.Fatal(err)
		}
		return db
	}
	m := migrationByVersion(t, 267)

	db := open("instance-event-node-uuid")
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&InstanceEvent{}, "NodeUUID") {
		t.Fatal("node_uuid was not added")
	}
	// Where an existing entry was written is not recorded: it stays empty,
	// not filled from wherever its instance is now.
	var row struct {
		Code     string
		NodeUUID *string
	}
	if err := db.Raw("SELECT code, node_uuid FROM instance_events WHERE id = 1").Scan(&row).Error; err != nil || row.Code != "INSTANCE_CREATED" || row.NodeUUID != nil {
		t.Fatalf("existing entry = %+v err=%v", row, err)
	}
	var marker SchemaMigration
	if err := db.First(&marker, 267).Error; err != nil || marker.Name != "instance_event_node_uuid" {
		t.Fatalf("marker = %+v err=%v", marker, err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("not idempotent: %v", err)
	}
	if err := db.Exec("DELETE FROM schema_migrations WHERE version = 267").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("rerun without marker: %v", err)
	}

	rollback := open("instance-event-node-uuid-rollback")
	want := errors.New("injected node_uuid failure")
	failing := migration{Version: m.Version, Name: m.Name, Apply: func(tx *gorm.DB) error {
		if err := m.Apply(tx); err != nil {
			return err
		}
		return want
	}}
	if err := applyMigration(rollback, failing); !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
	if rollback.Migrator().HasColumn(&InstanceEvent{}, "NodeUUID") {
		t.Fatal("the column survived the failed migration")
	}
	var count int64
	if err := rollback.Model(&SchemaMigration{}).Where("version = ?", 267).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("marker count = %d err=%v", count, err)
	}
	if err := migrateDB(rollback, []migration{m}); err != nil || !rollback.Migrator().HasColumn(&InstanceEvent{}, "NodeUUID") {
		t.Fatalf("restart after rollback: err=%v", err)
	}
}
