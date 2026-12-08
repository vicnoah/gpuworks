package store

import (
	"errors"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func TestDeploymentLaunchConfigChangedAtMigration(t *testing.T) {
	open := func(name string) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(memdb.DSN(t, name)), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.AutoMigrate(&SchemaMigration{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("CREATE TABLE deployments (id INTEGER PRIMARY KEY, name TEXT, desired_state TEXT, restart_requested_at DATETIME, created_at DATETIME)").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("INSERT INTO deployments (id, name, desired_state, created_at) VALUES (1, 'before', 'active', '2026-12-01 00:00:00')").Error; err != nil {
			t.Fatal(err)
		}
		return db
	}
	m := migrationByVersion(t, 266)

	db := open("deployment-launch-config-changed-at")
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&Deployment{}, "LaunchConfigChangedAt") {
		t.Fatal("launch_config_changed_at was not added")
	}
	// A deployment from before the column has no record of a save that was
	// not applied: unknown, not filled from any other time.
	var row struct {
		Name                  string
		LaunchConfigChangedAt *string
	}
	if err := db.Raw("SELECT name, launch_config_changed_at FROM deployments WHERE id = 1").Scan(&row).Error; err != nil || row.Name != "before" || row.LaunchConfigChangedAt != nil {
		t.Fatalf("existing deployment = %+v err=%v", row, err)
	}
	var marker SchemaMigration
	if err := db.First(&marker, 266).Error; err != nil || marker.Name != "deployment_launch_config_changed_at" {
		t.Fatalf("marker = %+v err=%v", marker, err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("not idempotent: %v", err)
	}
	if err := db.Exec("DELETE FROM schema_migrations WHERE version = 266").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("rerun without marker: %v", err)
	}

	rollback := open("deployment-launch-config-changed-at-rollback")
	want := errors.New("injected launch_config_changed_at failure")
	failing := migration{Version: m.Version, Name: m.Name, Apply: func(tx *gorm.DB) error {
		if err := m.Apply(tx); err != nil {
			return err
		}
		return want
	}}
	if err := applyMigration(rollback, failing); !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
	if rollback.Migrator().HasColumn(&Deployment{}, "LaunchConfigChangedAt") {
		t.Fatal("the column survived the failed migration")
	}
	var count int64
	if err := rollback.Model(&SchemaMigration{}).Where("version = ?", 266).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("marker count = %d err=%v", count, err)
	}
	if err := migrateDB(rollback, []migration{m}); err != nil || !rollback.Migrator().HasColumn(&Deployment{}, "LaunchConfigChangedAt") {
		t.Fatalf("restart after rollback: err=%v", err)
	}
}
