package store

import (
	"errors"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func TestBenchmarkRunAdmittedAtMigration(t *testing.T) {
	open := func(name string) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(memdb.DSN(t, name)), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.AutoMigrate(&SchemaMigration{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("CREATE TABLE benchmark_runs (id INTEGER PRIMARY KEY, name TEXT, load_origin TEXT, state TEXT, created_at DATETIME, started_at DATETIME)").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("INSERT INTO benchmark_runs (id, name, load_origin, state, created_at) VALUES (1, 'before', 'server', 'pending', '2026-12-01 00:00:00')").Error; err != nil {
			t.Fatal(err)
		}
		return db
	}
	m := migrationByVersion(t, 263)

	db := open("benchmark-run-admitted-at")
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&BenchmarkRun{}, "AdmittedAt") {
		t.Fatal("admitted_at was not added")
	}
	// A run from before the queue was never admitted by it: unknown, not
	// filled from created_at.
	var row struct {
		State      string
		AdmittedAt *string
	}
	if err := db.Raw("SELECT state, admitted_at FROM benchmark_runs WHERE id = 1").Scan(&row).Error; err != nil || row.State != "pending" || row.AdmittedAt != nil {
		t.Fatalf("existing run = %+v err=%v", row, err)
	}
	var marker SchemaMigration
	if err := db.First(&marker, 263).Error; err != nil || marker.Name != "benchmark_run_admitted_at" {
		t.Fatalf("marker = %+v err=%v", marker, err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("not idempotent: %v", err)
	}
	if err := db.Exec("DELETE FROM schema_migrations WHERE version = 263").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("rerun without marker: %v", err)
	}

	rollback := open("benchmark-run-admitted-at-rollback")
	want := errors.New("injected admitted_at failure")
	failing := migration{Version: m.Version, Name: m.Name, Apply: func(tx *gorm.DB) error {
		if err := m.Apply(tx); err != nil {
			return err
		}
		return want
	}}
	if err := applyMigration(rollback, failing); !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
	if rollback.Migrator().HasColumn(&BenchmarkRun{}, "AdmittedAt") {
		t.Fatal("the column survived the failed migration")
	}
	var count int64
	if err := rollback.Model(&SchemaMigration{}).Where("version = ?", 263).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("marker count = %d err=%v", count, err)
	}
	if err := migrateDB(rollback, []migration{m}); err != nil || !rollback.Migrator().HasColumn(&BenchmarkRun{}, "AdmittedAt") {
		t.Fatalf("restart after rollback: err=%v", err)
	}
}
