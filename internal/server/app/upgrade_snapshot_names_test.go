package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/filelock"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// docs/adr/0108: the upgrade snapshot proves a replicated database stopped by
// the store's runtime lease, and keeps the store off a half-restored data
// directory with the restore marker. Each name is spelled in both packages;
// this pins them to each other.
func TestUpgradeSnapshotNamesMatchTheStore(t *testing.T) {
	dir := t.TempDir()
	path, release, err := store.LockRuntimeDatabase(filepath.Join(dir, "gpuworks.db"))
	if err != nil {
		t.Skipf("runtime locks are not supported here: %v", err)
	}
	defer release()
	// selfinstall takes the lease by this name (runtimeLockName).
	if _, err := filelock.AcquireExisting(filepath.Join(filepath.Dir(path), "gpuworks.db.runtime.lock")); !errors.Is(err, filelock.ErrBusy) {
		t.Fatalf("the store's runtime lease is not gpuworks.db.runtime.lock: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, selfinstall.RestorePendingFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckRestoreCompleted(dir); err == nil {
		t.Fatalf("the store opens beside %s", selfinstall.RestorePendingFile)
	}
}
