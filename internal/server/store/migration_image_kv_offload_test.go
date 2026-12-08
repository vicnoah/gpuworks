package store

import (
	"errors"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// The four KV offload declaration columns (ADR 0098) start out as "not
// declared" on every existing row, so an upgraded catalog behaves as it did
// until the image manifest declares something.
func TestImageKVOffloadMigration(t *testing.T) {
	open := func(name string) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(memdb.DSN(t, name)), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sqlDB.Close() })
		if err := db.AutoMigrate(&SchemaMigration{}); err != nil {
			t.Fatal(err)
		}
		return db
	}
	legacy := func(db *gorm.DB) {
		if err := db.Exec("CREATE TABLE image_versions (id INTEGER PRIMARY KEY, image_ref TEXT, engine TEXT)").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("INSERT INTO image_versions (image_ref, engine) VALUES ('gpuworks/gpuworks-runner:dtk26.04-vllm0.21.0-r4', 'vllm')").Error; err != nil {
			t.Fatal(err)
		}
	}
	columns := []string{"KVMemoryTier", "KVDiskTier", "KVNeedsHMAOff", "KVDiskMinKernel"}
	m := migrationByVersion(t, 258)

	db := open("image-kv-offload")
	legacy(db)
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	for _, column := range columns {
		if !db.Migrator().HasColumn(&Image{}, column) {
			t.Fatalf("%s was not added", column)
		}
	}
	var row struct {
		KVMemoryTier, KVDiskTier, KVDiskMinKernel string
		KVNeedsHMAOff                             bool
	}
	if err := db.Table("image_versions").Select("kv_memory_tier, kv_disk_tier, kv_disk_min_kernel, kv_needs_hma_off").Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.KVMemoryTier != "" || row.KVDiskTier != "" || row.KVDiskMinKernel != "" || row.KVNeedsHMAOff {
		t.Fatalf("existing row = %+v, want nothing declared", row)
	}
	var marker SchemaMigration
	if err := db.First(&marker, 258).Error; err != nil || marker.Name != "image_kv_offload" {
		t.Fatalf("marker = %+v err=%v", marker, err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("not idempotent: %v", err)
	}
	if err := db.Exec("DELETE FROM schema_migrations WHERE version = 258").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("rerun without marker: %v", err)
	}

	rollback := open("image-kv-offload-rollback")
	legacy(rollback)
	want := errors.New("injected image_kv_offload failure")
	failing := migration{Version: m.Version, Name: m.Name, Apply: func(tx *gorm.DB) error {
		if err := m.Apply(tx); err != nil {
			return err
		}
		return want
	}}
	if err := applyMigration(rollback, failing); !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
	for _, column := range columns {
		if rollback.Migrator().HasColumn(&Image{}, column) {
			t.Fatalf("%s survived the failed migration", column)
		}
	}
	var count int64
	if err := rollback.Model(&SchemaMigration{}).Where("version = ?", 258).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("marker count = %d err=%v", count, err)
	}
	if err := migrateDB(rollback, []migration{m}); err != nil || !rollback.Migrator().HasColumn(&Image{}, "KVDiskMinKernel") {
		t.Fatalf("restart after rollback: err=%v", err)
	}

	empty := open("image-kv-offload-empty")
	if err := migrateDB(empty, []migration{m}); err != nil || empty.Migrator().HasTable(&Image{}) {
		t.Fatalf("without image_versions: err=%v", err)
	}
}
