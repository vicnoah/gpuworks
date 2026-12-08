//go:build linux && dqlite

package selfinstall

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// These open a real single-member replicated database, so they need the
// database process:
//
//	GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 \
//	  go test -tags dqlite,nosqlite3 -count=1 -run 'WithTheDatabaseProcess' ./internal/server/selfinstall/

func requireDatabaseProcess(t *testing.T) context.Context {
	t.Helper()
	if bin := os.Getenv("GPUWORKS_DQLITE_BIN"); bin == "" {
		if os.Getenv("GPUWORKS_TEST_STRICT") == "1" {
			t.Fatal("GPUWORKS_DQLITE_BIN must name the gpuworks-dqlite executable")
		}
		t.Skip("GPUWORKS_DQLITE_BIN does not name the gpuworks-dqlite executable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// replicaInstall is an installation whose database is a real single member
// holding the nodes named.
func replicaInstall(t *testing.T, ctx context.Context, nodes ...string) *harness {
	t.Helper()
	h := newHarness(t, t.TempDir())
	h.writeExistingInstall("v1.0.0")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(filepath.Join(h.layout.DataDir, "gpuworks.db") + suffix)
	}
	if err := os.Chmod(h.layout.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	addNodes(t, ctx, h.layout, nodes...)
	return h
}

func openReplica(t *testing.T, ctx context.Context, layout Layout) *store.Store {
	t.Helper()
	st, err := store.OpenRuntime(ctx, filepath.Join(layout.DataDir, "gpuworks.db"), bus.New(), store.ReplicatedBackend())
	if err != nil {
		t.Fatalf("open the replicated database: %v", err)
	}
	return st
}

func addNodes(t *testing.T, ctx context.Context, layout Layout, nodes ...string) {
	t.Helper()
	st := openReplica(t, ctx, layout)
	for _, uuid := range nodes {
		if _, err := st.RegisterNode(uuid, "token-hash", "host-"+uuid[:4]); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

func nodeIDs(t *testing.T, ctx context.Context, layout Layout) []string {
	t.Helper()
	st := openReplica(t, ctx, layout)
	defer st.Close()
	nodes, err := st.ListNodes()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, n := range nodes {
		ids = append(ids, n.UUID)
	}
	sort.Strings(ids)
	return ids
}

func identity(t *testing.T, layout Layout) string {
	t.Helper()
	return readFile(t, filepath.Join(layout.replicaDir(), "info.yaml")) + readFile(t, filepath.Join(layout.replicaDir(), "cluster.yaml"))
}

const (
	nodeBefore = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	nodeAfter  = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
)

// GWKS-606: a snapshot of a stopped single member restores to exactly that
// member: the rows written after it are gone, the member's identity is the
// same, it is still a single member and no SQLite file appears.
func TestUpgradeSnapshotRestoresTheReplicaWithTheDatabaseProcess(t *testing.T) {
	ctx := requireDatabaseProcess(t)
	h := replicaInstall(t, ctx, nodeBefore)
	who := identity(t, h.layout)
	archive, err := h.installer.createBackup(ctx, "v1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	addNodes(t, ctx, h.layout, nodeAfter)
	if got := nodeIDs(t, ctx, h.layout); len(got) != 2 {
		t.Fatalf("nodes before the restore = %v", got)
	}
	if err := h.installer.restoreBackup(archive); err != nil {
		t.Fatal(err)
	}
	if got := nodeIDs(t, ctx, h.layout); len(got) != 1 || got[0] != nodeBefore {
		t.Fatalf("nodes after the restore = %v, want only %s", got, nodeBefore)
	}
	if identity(t, h.layout) != who {
		t.Fatal("the restored member has another identity")
	}
	if expanded, err := store.HasExpandedRuntime(filepath.Join(h.layout.DataDir, "gpuworks.db")); err != nil || expanded {
		t.Fatalf("expanded = %v, %v", expanded, err)
	}
	if _, err := os.Lstat(filepath.Join(h.layout.DataDir, "gpuworks.db")); !os.IsNotExist(err) {
		t.Fatal("a SQLite file appeared beside the replica")
	}
	var replicaBytes int64
	_ = filepath.Walk(h.layout.replicaDir(), func(_ string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			replicaBytes += info.Size()
		}
		return nil
	})
	if info, err := os.Stat(archive); err == nil {
		t.Logf("replica %d bytes on disk, archive %d bytes", replicaBytes, info.Size())
	}
}

// GWKS-605: a console upgrade on a single member. The new release's first
// start copies the stopped replica in, rows written before the restart
// included; it then writes more and fails, and the rollback brings back the
// replica as it was at the restart.
func TestConsoleUpgradeRestoresTheReplicaWithTheDatabaseProcess(t *testing.T) {
	ctx := requireDatabaseProcess(t)
	h := replicaInstall(t, ctx, nodeBefore)
	h.prepareInServiceDatabase()
	up, err := h.installer.StageSelectedInService(ctx, "v1.0.0", openArchive(t, h.writeArchive("v2.0.0", []byte("new binary"))),
		InServiceDatabase{Replicated: true}, "admin", "", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	// Written by the old server between staging and its exit.
	addNodes(t, ctx, h.layout, nodeAfter)
	guard, err := guardStartWith(h.layout, "v2.0.0", ModeSystemd, time.Now(), h.deps)
	if err != nil || guard.Pending == nil || guard.Pending.ReplicaPending {
		t.Fatalf("first start = %+v, %v", guard, err)
	}
	// The new release migrates and writes, then never comes up.
	addNodes(t, ctx, h.layout, "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3")
	for start := 2; start <= maxUpgradeStarts+1; start++ {
		guard, err = guardStartWith(h.layout, "v2.0.0", ModeSystemd, time.Now(), h.deps)
		if err != nil {
			t.Fatalf("start %d: %v", start, err)
		}
	}
	if !guard.RolledBack || guard.Pending.Backup != up.Backup {
		t.Fatalf("last start = %+v", guard)
	}
	if got := nodeIDs(t, ctx, h.layout); len(got) != 2 || got[0] != nodeBefore || got[1] != nodeAfter {
		t.Fatalf("nodes after the rollback = %v", got)
	}
	if got := readFile(t, h.layout.Binary()); got != "old binary" {
		t.Fatalf("binary = %q", got)
	}
}

// The store refuses a live snapshot of the replicated database instead of
// handing back the database process's authorization error.
func TestSnapshotToRefusesTheReplicaWithTheDatabaseProcess(t *testing.T) {
	ctx := requireDatabaseProcess(t)
	h := replicaInstall(t, ctx)
	st := openReplica(t, ctx, h.layout)
	defer st.Close()
	if err := st.SnapshotTo(filepath.Join(t.TempDir(), "snapshot.db")); err != store.ErrSnapshotNeedsSQLite {
		t.Fatalf("err = %v", err)
	}
}
