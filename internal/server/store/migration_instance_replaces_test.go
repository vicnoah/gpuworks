package store

import (
	"errors"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// Migration 301 adds instances.replaces_instance: existing rows replace
// none, a re-run changes nothing, and a failure part way rolls back the
// column and the marker together.
//
//	go test -tags tenantguard -run '^TestInstanceReplacesMigration$' ./internal/server/store/
func TestInstanceReplacesMigration(t *testing.T) {
	open := func(name string) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(memdb.DSN(t, name)), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.AutoMigrate(&SchemaMigration{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("CREATE TABLE instances (id INTEGER PRIMARY KEY, uuid TEXT, deployment_id INTEGER, state TEXT, created_at DATETIME)").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("INSERT INTO instances (id, uuid, deployment_id, state, created_at) VALUES (1, 'before', 1, 'running', '2026-12-01 00:00:00')").Error; err != nil {
			t.Fatal(err)
		}
		return db
	}
	m := migrationByVersion(t, 301)

	db := open("instance-replaces")
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&instanceReplacesColumn{}, "ReplacesInstance") {
		t.Fatal("replaces_instance was not added")
	}
	var row struct {
		UUID             string
		ReplacesInstance string
	}
	if err := db.Raw("SELECT uuid, replaces_instance FROM instances WHERE id = 1").Scan(&row).Error; err != nil || row.UUID != "before" || row.ReplacesInstance != "" {
		t.Fatalf("existing instance = %+v err=%v, want it to replace none", row, err)
	}
	if err := db.Exec("INSERT INTO instances (id, uuid, deployment_id, state) VALUES (2, 'after', 1, 'pending')").Error; err != nil {
		t.Fatalf("a row written without the column: %v", err)
	}
	var marker SchemaMigration
	if err := db.First(&marker, 301).Error; err != nil || marker.Name != "instance_replaces" {
		t.Fatalf("marker = %+v err=%v", marker, err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("not idempotent: %v", err)
	}
	if err := db.Exec("DELETE FROM schema_migrations WHERE version = 301").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("rerun without marker: %v", err)
	}

	rollback := open("instance-replaces-rollback")
	want := errors.New("injected replaces_instance failure")
	failing := migration{Version: m.Version, Name: m.Name, Apply: func(tx *gorm.DB) error {
		if err := m.Apply(tx); err != nil {
			return err
		}
		return want
	}}
	if err := applyMigration(rollback, failing); !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
	if rollback.Migrator().HasColumn(&instanceReplacesColumn{}, "ReplacesInstance") {
		t.Fatal("the column survived the failed migration")
	}
	var count int64
	if err := rollback.Model(&SchemaMigration{}).Where("version = ?", 301).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("marker count = %d err=%v", count, err)
	}
	if err := migrateDB(rollback, []migration{m}); err != nil || !rollback.Migrator().HasColumn(&instanceReplacesColumn{}, "ReplacesInstance") {
		t.Fatalf("restart after rollback: err=%v", err)
	}
}
