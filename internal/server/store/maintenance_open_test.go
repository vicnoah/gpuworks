package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/uninstallcheck"
)

// replicaDir is a data directory that holds only a replicated database's
// native directory, the way a single member's does.
func replicaDir(t *testing.T) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "gpuworks.db")
	if err := os.Mkdir(path+".dqlite", 0o700); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

// entries lists what dir holds, so a test can show an open created nothing.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

// A SQLite open of a path whose replicated database exists refuses, and
// leaves no SQLite file behind: the next start of a server with the cluster
// runtime would refuse that file (docs/adr/0107 decision 2). Every SQLite
// opener goes through OpenWith, so none of them can create it.
func TestOpenWithRefusesToCreateSQLiteBesideAReplicatedDatabase(t *testing.T) {
	dir, path := replicaDir(t)
	for name, open := range map[string]func() (*Store, error){
		"Open":            func() (*Store, error) { return Open(path, bus.New()) },
		"OpenWith":        func() (*Store, error) { return OpenWith(path, bus.New(), OpenOptions{}) },
		"OpenMaintenance": func() (*Store, error) { return OpenMaintenance(context.Background(), path, bus.New(), OpenOptions{}) },
	} {
		st, err := open()
		var replicated *ReplicatedDatabaseError
		if !errors.As(err, &replicated) || replicated.Path != path {
			if st != nil {
				st.Close()
			}
			t.Fatalf("%s beside a replicated database = %v, want *ReplicatedDatabaseError", name, err)
		}
		if got := entries(t, dir); len(got) != 1 || got[0] != "gpuworks.db.dqlite" {
			t.Fatalf("%s left %v in the data directory", name, got)
		}
	}
	// An existing SQLite file still opens: converting it is what replaces it.
	sqliteDir := t.TempDir()
	st, err := Open(filepath.Join(sqliteDir, "gpuworks.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.Mkdir(filepath.Join(sqliteDir, "gpuworks.db.dqlite"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err = Open(filepath.Join(sqliteDir, "gpuworks.db"), bus.New())
	if err != nil {
		t.Fatalf("an existing SQLite file beside a native directory: %v", err)
	}
	st.Close()
}

// OpenMaintenance releases what the caller hung on it once the store has
// closed, and when the open fails.
func TestOpenMaintenanceRunsReleaseAfterCloseAndOnFailure(t *testing.T) {
	released := 0
	st, err := OpenMaintenance(context.Background(), filepath.Join(t.TempDir(), "gpuworks.db"), bus.New(), OpenOptions{Release: func() { released++ }})
	if err != nil {
		t.Fatal(err)
	}
	if released != 0 {
		t.Fatal("released before the store closed")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if released != 1 {
		t.Fatalf("released %d times after close", released)
	}
	_, path := replicaDir(t)
	if _, err := OpenMaintenance(context.Background(), path, bus.New(), OpenOptions{Release: func() { released++ }}); err == nil {
		t.Fatal("opened SQLite beside a replicated database")
	}
	if released != 2 {
		t.Fatalf("released %d times after a failed open", released)
	}
}

// A build without the cluster runtime cannot read a replicated database's
// version markers, and says so: it never answers "no markers", which
// `plugin compat` would report as compatible.
func TestReadPluginMarkersRefusesAReplicatedDatabase(t *testing.T) {
	_, path := replicaDir(t)
	var replicated *ReplicatedDatabaseError
	if _, err := ReadPluginMarkers(path); !errors.As(err, &replicated) {
		t.Fatalf("markers of a replicated database = %v, want *ReplicatedDatabaseError", err)
	}
	if _, err := ReadPluginMarkersWith(context.Background(), path, OpenOptions{}); !errors.As(err, &replicated) {
		t.Fatalf("markers on SQLite of a replicated database = %v, want *ReplicatedDatabaseError", err)
	}
}

// The uninstall checklist of a replicated database that this build cannot
// read carries a reason code, not only prose.
func TestUninstallInventoryOfAReplicatedDatabaseWithoutTheClusterRuntime(t *testing.T) {
	_, path := replicaDir(t)
	items := ReadUninstallInventoryWith(context.Background(), path, OpenOptions{})
	if len(items) != 1 || items[0].ID != "server.database" || items[0].Status != uninstallcheck.Unknown || items[0].Code != messages.ErrorUninstallDatabaseNeedsClusterRuntime {
		t.Fatalf("items = %+v", items)
	}
}

// Before it takes any lock, a maintenance open of a replicated database
// refuses what the files alone decide, and creates nothing doing so.
func TestInspectMaintenanceReplicaRefusesFromTheFiles(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	var none *NoDatabaseError
	if _, err := inspectMaintenanceReplica(filepath.Join(missing, "gpuworks.db")); !errors.As(err, &none) {
		t.Fatalf("missing data directory = %v", err)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the inspection created the data directory: %v", err)
	}
	empty := t.TempDir()
	if _, err := inspectMaintenanceReplica(filepath.Join(empty, "gpuworks.db")); !errors.As(err, &none) {
		t.Fatalf("no native directory = %v", err)
	}
	if got := entries(t, empty); len(got) != 0 {
		t.Fatalf("the inspection left %v", got)
	}
	_, path := replicaDir(t)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var convert *SQLiteConversionRequiredError
	if _, err := inspectMaintenanceReplica(path); !errors.As(err, &convert) {
		t.Fatalf("SQLite file beside the native directory = %v", err)
	}
	_, joining := replicaDir(t)
	if err := os.Mkdir(joining+".join", 0o700); err != nil {
		t.Fatal(err)
	}
	var member *ClusterMemberDatabaseError
	if _, err := inspectMaintenanceReplica(joining); !errors.As(err, &member) {
		t.Fatalf("unfinished join = %v", err)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		_, own := replicaDir(t)
		if as, err := inspectMaintenanceReplica(own); err != nil || as != nil {
			t.Fatalf("own database = %+v, %v; want this account", as, err)
		}
	}
}

// The maintenance lease never creates the data directory.
func TestMaintenanceLeaseDoesNotCreateTheDataDirectory(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	var none *NoDatabaseError
	if _, _, err := lockMaintenanceDatabase(filepath.Join(missing, "gpuworks.db")); !errors.As(err, &none) {
		t.Fatalf("lease in a missing data directory = %v", err)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the lease created the data directory: %v", err)
	}
}

// A lease another process holds is reported as the database being in use.
func TestMaintenanceLeaseHeldElsewhereIsInUse(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("file locks are supported on Linux and macOS only")
	}
	path := filepath.Join(t.TempDir(), "gpuworks.db")
	_, release, err := LockRuntimeDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var inUse *DatabaseInUseError
	if _, _, err := lockMaintenanceDatabase(path); !errors.As(err, &inUse) {
		t.Fatalf("held lease = %v, want *DatabaseInUseError", err)
	}
}
