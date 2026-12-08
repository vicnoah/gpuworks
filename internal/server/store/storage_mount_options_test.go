package store

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/storagerules"
)

// The options a node mounted a storage with are kept as it reported them,
// written only when they change (ADR 0116 decision 2).
func TestApplyStorageStatusKeepsTheMountOptions(t *testing.T) {
	f := newStorageFixture(t)
	ready := proto.StorageStatus{ID: f.nfs.ID, State: proto.StorageStateReady, Path: "/mnt/gpuworks/model-archive", Writable: true,
		MountOptions: "rw,vers=4.1,noatime"}
	f.report(t, f.n1, ready)
	row, err := f.st.StorageNodeStateFor(f.nfs.ID, f.n1.ID)
	if err != nil || row.MountOptions != "rw,vers=4.1,noatime" {
		t.Fatalf("row = %+v %v", row, err)
	}
	time.Sleep(5 * time.Millisecond)
	f.report(t, f.n1, ready)
	if again, _ := f.st.StorageNodeStateFor(f.nfs.ID, f.n1.ID); !again.UpdatedAt.Equal(row.UpdatedAt) {
		t.Fatal("an unchanged report rewrote the row")
	}
	remounted := ready
	remounted.MountOptions = "rw,vers=4.2,noatime"
	f.report(t, f.n1, remounted)
	if row, _ = f.st.StorageNodeStateFor(f.nfs.ID, f.n1.ID); row.MountOptions != "rw,vers=4.2,noatime" {
		t.Fatalf("new options not written: %+v", row)
	}
	adopted := ready
	adopted.MountOptions = ""
	f.report(t, f.n1, adopted)
	if row, _ = f.st.StorageNodeStateFor(f.nfs.ID, f.n1.ID); row.MountOptions != "" {
		t.Fatalf("a report without options kept the old ones: %+v", row)
	}
}

// The column holds the longest options a node can report: a storage's
// longest options with the defaults the agent adds.
func TestStorageNodeMountOptionsColumnFitsTheEffectiveOptions(t *testing.T) {
	s, err := schema.Parse(&StorageNodeState{}, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	field := s.LookUpField("MountOptions")
	if field == nil || field.Size != storagerules.MaxEffectiveMountOptionsLen {
		t.Fatalf("storage_node_states.mount_options size = %v, want %d", field, storagerules.MaxEffectiveMountOptionsLen)
	}
	storage, err := schema.Parse(&Storage{}, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	if got := storage.LookUpField("MountOptions").Size; got != storagerules.MaxMountOptionsLen {
		t.Fatalf("storages.mount_options size = %d, want %d", got, storagerules.MaxMountOptionsLen)
	}
}

// Node states from before the column gain it empty (the options are not
// known until the node mounts again); the migration is idempotent, rolls
// back with its marker, and applies again after a rollback.
func TestStorageNodeMountOptionsMigration(t *testing.T) {
	s := newTestStore(t)
	if err := s.db.Create(&StorageNodeState{StorageID: 1, NodeID: 1, State: "ready", Path: "/mnt/models", Writable: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := dropColumns(s.db, "storage_node_states", "mount_options"); err != nil {
		t.Fatal(err)
	}
	m := migrationByName(t, "storage_node_mount_options")
	if err := s.db.Exec("DELETE FROM schema_migrations WHERE version = ?", m.Version).Error; err != nil {
		t.Fatal(err)
	}
	has := func() bool { return s.db.Migrator().HasColumn(&StorageNodeState{}, "MountOptions") }
	boom := errors.New("after column")
	failed := m
	failed.Apply = func(tx *gorm.DB) error {
		if err := m.Apply(tx); err != nil {
			return err
		}
		return boom
	}
	if err := applyMigration(s.db, failed); !errors.Is(err, boom) {
		t.Fatalf("rollback = %v", err)
	}
	if has() {
		t.Fatal("the failed transaction kept the column")
	}
	var count int64
	if err := s.db.Model(&SchemaMigration{}).Where("version = ?", m.Version).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("the failed transaction kept the marker: %d %v", count, err)
	}
	for range 2 {
		if err := migrateDB(s.db, []migration{m}); err != nil {
			t.Fatal(err)
		}
	}
	if !has() {
		t.Fatal("column missing")
	}
	var marker SchemaMigration
	if err := s.db.First(&marker, m.Version).Error; err != nil || marker.Name != "storage_node_mount_options" {
		t.Fatalf("marker = %+v %v", marker, err)
	}
	var row StorageNodeState
	if err := s.db.First(&row).Error; err != nil || row.MountOptions != "" || row.Path != "/mnt/models" || !row.Writable {
		t.Fatalf("old row = %+v (%v)", row, err)
	}
	if err := dropColumns(s.db, "storage_node_states", "mount_options"); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("DELETE FROM schema_migrations WHERE version = ?", m.Version).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(s.db, []migration{m}); err != nil {
		t.Fatalf("restart after rollback: %v", err)
	}
	if !has() {
		t.Fatal("after rollback, column missing")
	}
	var sql string
	if err := s.db.Raw("SELECT sql FROM sqlite_master WHERE name = 'storage_node_states'").Scan(&sql).Error; err != nil || !strings.Contains(sql, "mount_options") {
		t.Fatalf("schema = %s %v", sql, err)
	}
}
