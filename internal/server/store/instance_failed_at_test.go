package store

import (
	"errors"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// When an instance failed is written once, by the server's failure and by an
// agent's report alike, and no later write to the failed row moves it.
//
//	go test ./internal/server/store -run TestFailedAtIsWrittenOncePerFailure
func TestFailedAtIsWrittenOncePerFailure(t *testing.T) {
	st, err := Open(memdb.DSN(t, "failed-at"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node, err := st.RegisterNode("failed-at-node", HashToken("token"), "failed-at-node")
	if err != nil {
		t.Fatal(err)
	}
	model, err := st.UpsertModel(&Model{Source: "huggingface", SourceID: "acme/failed-at", Revision: "main", Name: "failed-at"})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := st.CreateDeployment(&Deployment{ModelID: model.ID, NodeID: node.ID, ServedName: "failed-at", State: "active", Engine: "vllm"})
	if err != nil {
		t.Fatal(err)
	}
	read := func(uuid string) Instance {
		t.Helper()
		inst, err := st.InstanceByUUID(uuid)
		if err != nil {
			t.Fatal(err)
		}
		return *inst
	}
	exited := proto.RuntimeFailure{Code: proto.ErrorContainerExited}

	server, err := st.CreateInstance(&Instance{UUID: "server-failed", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning})
	if err != nil {
		t.Fatal(err)
	}
	if read(server.UUID).FailedAt != nil {
		t.Fatal("a running instance has a failure time")
	}
	if err := st.SetInstanceFailed(server.UUID, exited, "container exited"); err != nil {
		t.Fatal(err)
	}
	first := read(server.UUID).FailedAt
	if first == nil {
		t.Fatal("the server's failure wrote no failure time")
	}
	if err := st.SetInstanceFailed(server.UUID, proto.RuntimeFailure{Code: proto.ErrorUnitRankGone}, "the rank is gone"); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&Instance{}).Where("uuid = ?", server.UUID).Update("message", "rewritten").Error; err != nil {
		t.Fatal(err)
	}
	if again := read(server.UUID).FailedAt; again == nil || !again.Equal(*first) {
		t.Fatalf("failure time after later writes = %v, want %v", again, first)
	}

	agent, err := st.CreateInstance(&Instance{UUID: "agent-failed", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateInstanceStatus(proto.InstanceStatus{UUID: agent.UUID, State: proto.InstRunning}); err != nil {
		t.Fatal(err)
	}
	if read(agent.UUID).FailedAt != nil {
		t.Fatal("a running report wrote a failure time")
	}
	if err := st.UpdateInstanceStatus(proto.InstanceStatus{UUID: agent.UUID, State: proto.InstFailed, Message: "exited", RuntimeFailure: &exited}); err != nil {
		t.Fatal(err)
	}
	reported := read(agent.UUID).FailedAt
	if reported == nil {
		t.Fatal("the agent's failure report wrote no failure time")
	}
	if err := st.UpdateInstanceStatus(proto.InstanceStatus{UUID: agent.UUID, State: proto.InstFailed, Message: "exited again", RuntimeFailure: &exited}); err != nil {
		t.Fatal(err)
	}
	if again := read(agent.UUID).FailedAt; again == nil || !again.Equal(*reported) {
		t.Fatalf("failure time after a repeated report = %v, want %v", again, reported)
	}
}

func TestInstanceFailedAtMigration(t *testing.T) {
	open := func(name string) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(memdb.DSN(t, name)), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.AutoMigrate(&SchemaMigration{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`CREATE TABLE instances (id INTEGER PRIMARY KEY, uuid TEXT, state TEXT)`).Error; err != nil {
			t.Fatal(err)
		}
		return db
	}
	m := migrationByVersion(t, 255)

	db := open("instance-failed-at")
	if err := db.Exec("INSERT INTO instances (uuid, state) VALUES ('legacy', 'failed')").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&Instance{}, "FailedAt") {
		t.Fatal("failed_at was not added")
	}
	var legacy Instance
	if err := db.Where("uuid = ?", "legacy").First(&legacy).Error; err != nil || legacy.FailedAt != nil {
		t.Fatalf("legacy failure time = %v, err=%v; want unknown", legacy.FailedAt, err)
	}
	var marker SchemaMigration
	if err := db.First(&marker, 255).Error; err != nil || marker.Name != "instance_failed_at" {
		t.Fatalf("marker = %+v err=%v", marker, err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("not idempotent: %v", err)
	}
	if err := db.Exec("DELETE FROM schema_migrations WHERE version = 255").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("rerun without marker: %v", err)
	}

	rollback := open("instance-failed-at-rollback")
	want := errors.New("injected failed_at failure")
	failing := migration{Version: m.Version, Name: m.Name, Apply: func(tx *gorm.DB) error {
		if err := m.Apply(tx); err != nil {
			return err
		}
		return want
	}}
	if err := applyMigration(rollback, failing); !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
	if rollback.Migrator().HasColumn(&Instance{}, "FailedAt") {
		t.Fatal("the column survived the failed migration")
	}
	var count int64
	if err := rollback.Model(&SchemaMigration{}).Where("version = ?", 255).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("marker count = %d err=%v", count, err)
	}
	if err := migrateDB(rollback, []migration{m}); err != nil || !rollback.Migrator().HasColumn(&Instance{}, "FailedAt") {
		t.Fatalf("restart after rollback: err=%v", err)
	}

	empty, err := gorm.Open(sqlite.Open(memdb.DSN(t, "instance-failed-at-empty")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := empty.AutoMigrate(&SchemaMigration{}); err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(empty, []migration{m}); err != nil || empty.Migrator().HasTable(&Instance{}) {
		t.Fatalf("without instances: err=%v", err)
	}
}
