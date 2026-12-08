package store

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
)

// failSettingsReads makes every read of the settings table fail the way a
// replicated read fails during an election, while writes still commit; the
// returned function ends it. Only the settings table is affected, so what
// the code under test reads besides a setting still answers.
func failSettingsReads(t *testing.T, st *Store) func() {
	t.Helper()
	var on atomic.Bool
	on.Store(true)
	name := "test:fail-settings-reads"
	if err := st.DB().Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if on.Load() && tx.Statement.Table == "settings" {
			_ = tx.AddError(driver.ErrBadConn)
		}
	}); err != nil {
		t.Fatal(err)
	}
	stop := func() { on.Store(false) }
	t.Cleanup(func() { stop(); _ = st.DB().Callback().Query().Remove(name) })
	return stop
}

// A setting seeded when it is absent is only seeded when the read says it is
// absent: a read that fails is returned and nothing is written, so the value
// an operator saved survives. On a cluster these run with every business
// generation, around elections, and a default written then is what every
// member acts on from then on. Before, a failed read was taken for "absent"
// and the defaults replaced the stored values.
func TestEnsuringASettingWritesNothingWhenItsReadFails(t *testing.T) {
	def := DefaultDataRetention(72*time.Hour, "Asia/Shanghai")
	for _, tc := range []struct {
		name   string
		key    SettingKey
		seed   func(*Store) error
		ensure func(*Store) error
	}{
		{"data retention", SettingDataRetention, func(st *Store) error {
			edited := def
			edited.LogsHours, edited.TimeZone = 480, "UTC"
			return st.SetDataRetention(edited)
		}, func(st *Store) error { _, _, err := st.EnsureDataRetention(def); return err }},
		{"terminal policy", SettingTerminalPolicy, func(st *Store) error {
			return st.SetSetting(SettingTerminalPolicy, `{"enabled":false,"idle_timeout_min":5,"grace_sec":10,"max_per_node":1,"max_global":1}`)
		}, func(st *Store) error { return st.EnsureTerminalSettings() }},
		{"deployment policy", SettingDeploymentPolicy, func(st *Store) error {
			p := DefaultDeploymentPolicy()
			p.PendingTimeoutSec *= 2
			raw, err := json.Marshal(p)
			if err != nil {
				return err
			}
			return st.SetSetting(SettingDeploymentPolicy, string(raw))
		}, func(st *Store) error { return st.EnsureDeploymentPolicy() }},
		{"control plane identity", SettingControlPlane, func(st *Store) error {
			return st.SetSetting(SettingControlPlane, `{"id":"cp-1","name":"site a"}`)
		}, func(st *Store) error { _, err := st.EnsureControlPlaneIdentity(); return err }},
		{"control plane rename", SettingControlPlane, func(st *Store) error {
			return st.SetSetting(SettingControlPlane, `{"id":"cp-1","name":"site a"}`)
		}, func(st *Store) error { _, err := st.SetControlPlaneName("site b"); return err }},
		{"official catalogs", SettingOfficialCatalogs, func(st *Store) error {
			if err := st.RecordEmbeddedCatalogsApplied("build-1"); err != nil {
				return err
			}
			return st.RecordImageCatalogImport("2026.12.1", false)
		}, func(st *Store) error { return st.RecordImageCatalogImport("2026.12.2", true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newTestStore(t)
			if err := tc.seed(st); err != nil {
				t.Fatal(err)
			}
			before := st.GetSetting(tc.key)
			stop := failSettingsReads(t, st)
			err := tc.ensure(st)
			stop()
			if !errors.Is(err, driver.ErrBadConn) {
				t.Errorf("a failed read answered %v, want the read error", err)
			}
			if after := st.GetSetting(tc.key); after != before {
				t.Fatalf("a failed read wrote %s: %s, was %s", tc.key, after, before)
			}
		})
	}
}

// A node's desired state needs this control plane's identity for the staging
// path of a shared row and for its storages' heartbeats. When the identity
// cannot be read the whole list is refused (and built again), never sent
// without those tasks, which the node would take for tasks to drop, nor with
// an identity made up on the spot.
func TestANodesTasksAreRefusedWhenTheIdentityCannotBeRead(t *testing.T) {
	f := newStorageFixture(t)
	st := f.st
	identity := controlPlaneIdentityOf(t, st)
	f.report(t, f.n1, proto.StorageStatus{ID: f.nfs.ID, State: proto.StorageStateReady, Path: "/mnt/gpuworks/model-archive", Writable: true})
	row, err := st.PrepareModelDownload(FileRef{ModelID: f.model.ID, StorageID: f.nfs.ID}, SharedModelRelPath(f.model))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetModelFileWriter(row.ID, f.n1.ID); err != nil {
		t.Fatal(err)
	}
	if row, err = st.ModelFileByID(row.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.ModelFileTask(row, f.model); !ok {
		t.Fatal("the shared row is no task even with the identity")
	}
	stop := failSettingsReads(t, st)
	tasks, err := st.ModelFileTasksForNode(f.n1.ID)
	if !errors.Is(err, driver.ErrBadConn) || tasks != nil {
		t.Errorf("model file tasks without the identity = %+v, %v", tasks, err)
	}
	if storages, err := st.StorageTasksForNode(f.n1); !errors.Is(err, driver.ErrBadConn) || storages != nil {
		t.Errorf("storage tasks without the identity = %+v, %v", storages, err)
	}
	if _, ok := st.ModelFileTask(row, f.model); ok {
		t.Error("a shared row's task was built without the identity")
	}
	stop()
	if got := controlPlaneIdentityOf(t, st); got != identity {
		t.Fatalf("the identity changed from %+v to %+v", identity, got)
	}
	tasks, err = st.ModelFileTasksForNode(f.n1.ID)
	if err != nil || len(tasks) != 1 || tasks[0].Staging != ".gpuworks/incoming/"+identity.ID+"/Qwen/Qwen3-8B" {
		t.Fatalf("tasks once the identity reads = %+v, %v", tasks, err)
	}
}
