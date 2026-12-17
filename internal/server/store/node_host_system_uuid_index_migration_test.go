package store

import (
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func nodeHostSystemUUIDIndexMigration(t *testing.T) migration {
	t.Helper()
	for _, m := range migrations {
		if m.Name == "node_host_system_uuid_index" {
			return m
		}
	}
	t.Fatal("node_host_system_uuid_index migration is missing")
	return migration{}
}

func nodeTableIndexNames(t *testing.T, db *gorm.DB) map[string]bool {
	t.Helper()
	var names []string
	if err := db.Raw("SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'nodes'").Scan(&names).Error; err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, name := range names {
		found[name] = true
	}
	return found
}

func TestNodeHostSystemUUIDIndexMigrationCreatesIndexIdempotently(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(memdb.DSN(t, "node-host-system-uuid-index-migration")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&SchemaMigration{}, &Node{}); err != nil {
		t.Fatal(err)
	}
	// Simulate an upgraded database whose nodes table predates the index tag.
	if err := db.Exec("DROP INDEX IF EXISTS idx_nodes_host_system_uuid").Error; err != nil {
		t.Fatal(err)
	}
	if found := nodeTableIndexNames(t, db); found["idx_nodes_host_system_uuid"] {
		t.Fatalf("idx_nodes_host_system_uuid still present before migration: %v", found)
	}

	m := nodeHostSystemUUIDIndexMigration(t)
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	if found := nodeTableIndexNames(t, db); !found["idx_nodes_host_system_uuid"] {
		t.Fatalf("idx_nodes_host_system_uuid was not created; have %v", found)
	}
	var marker SchemaMigration
	if err := db.Where("version = ?", m.Version).First(&marker).Error; err != nil {
		t.Fatalf("migration marker missing: %v", err)
	}
	if marker.Name != m.Name {
		t.Fatalf("marker name = %q, want %q", marker.Name, m.Name)
	}
	// Re-running must neither fail nor duplicate the marker.
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("second run: %v", err)
	}
	var markers int64
	if err := db.Model(&SchemaMigration{}).Where("version = ?", m.Version).Count(&markers).Error; err != nil || markers != 1 {
		t.Fatalf("marker count = %d err = %v", markers, err)
	}
}

func TestNodeHostSystemUUIDIndexMigrationSkipsAMissingTable(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(memdb.DSN(t, "node-host-system-uuid-index-no-table")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&SchemaMigration{}); err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{nodeHostSystemUUIDIndexMigration(t)}); err != nil {
		t.Fatalf("migration on a database without nodes: %v", err)
	}
	if db.Migrator().HasTable(&Node{}) {
		t.Fatal("the migration created the nodes table it was supposed to skip")
	}
}
