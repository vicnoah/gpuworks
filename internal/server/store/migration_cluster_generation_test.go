package store

import (
	"errors"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// Migration 311 adds cluster_identities.generation: an existing cluster is
// generation 0, a negative generation is refused, a re-run changes nothing,
// and a failure part way rolls back the column and the marker together.
//
//	go test -tags tenantguard -run '^TestClusterGenerationMigration$' ./internal/server/store/
func TestClusterGenerationMigration(t *testing.T) {
	open := func(name string) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(memdb.DSN(t, name)), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.AutoMigrate(&SchemaMigration{}, &ClusterIdentity{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("INSERT INTO cluster_identities (id, cluster_id, ca_fingerprint, protocol, created_at) VALUES (1, 'c1', 'f1', 1, '2026-12-01 00:00:00')").Error; err != nil {
			t.Fatal(err)
		}
		return db
	}
	m := migrationByVersion(t, 311)
	if m.Name != "cluster_generation" {
		t.Fatalf("migration 311 = %q", m.Name)
	}

	db := open("cluster-generation")
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	generation := func() uint64 {
		t.Helper()
		value, present, err := clusterGeneration(db)
		if err != nil || !present {
			t.Fatalf("generation: present=%v err=%v", present, err)
		}
		return value
	}
	if got := generation(); got != 0 {
		t.Fatalf("existing cluster is generation %d, want 0", got)
	}
	if err := db.Exec("UPDATE cluster_identities SET generation = -1 WHERE id = 1").Error; err == nil {
		t.Fatal("a negative generation was accepted")
	}
	if err := db.Exec("UPDATE cluster_identities SET generation = 1765000000000 WHERE id = 1").Error; err != nil {
		t.Fatal(err)
	}
	if got := generation(); got != 1765000000000 {
		t.Fatalf("generation = %d", got)
	}
	var marker SchemaMigration
	if err := db.First(&marker, 311).Error; err != nil || marker.Name != "cluster_generation" {
		t.Fatalf("marker = %+v err=%v", marker, err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("not idempotent: %v", err)
	}
	if err := db.Exec("DELETE FROM schema_migrations WHERE version = 311").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("rerun without marker: %v", err)
	}

	rollback := open("cluster-generation-rollback")
	want := errors.New("injected cluster_generation failure")
	failing := migration{Version: m.Version, Name: m.Name, Apply: func(tx *gorm.DB) error {
		if err := m.Apply(tx); err != nil {
			return err
		}
		return want
	}}
	if err := applyMigration(rollback, failing); !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
	if rollback.Migrator().HasColumn("cluster_identities", "generation") {
		t.Fatal("the column survived the failed migration")
	}
	var count int64
	if err := rollback.Model(&SchemaMigration{}).Where("version = ?", 311).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("marker count = %d err=%v", count, err)
	}
	if err := migrateDB(rollback, []migration{m}); err != nil || !rollback.Migrator().HasColumn("cluster_identities", "generation") {
		t.Fatalf("restart after rollback: err=%v", err)
	}

	// A store that was never a cluster member has no identity table; the
	// migration leaves it alone.
	bare, err := gorm.Open(sqlite.Open(memdb.DSN(t, "cluster-generation-bare")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := bare.AutoMigrate(&SchemaMigration{}); err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(bare, []migration{m}); err != nil || bare.Migrator().HasTable("cluster_identities") {
		t.Fatalf("a store without the table: err=%v", err)
	}
}
