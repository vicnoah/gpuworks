//go:build linux && dqlite

package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/uninstallcheck"
)

// singleMember creates a single-member replicated database the way serve
// does, with one open terminal session, and closes it.
func singleMember(t *testing.T) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, "gpuworks.db")
	st, err := OpenRuntimeWith(dqliteTestContext(t), path, bus.New(), OpenOptions{Backend: ReplicatedBackend()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateTerminalSession(&TerminalSession{Username: "admin", NodeUUID: "n", Target: "host"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

func maintenanceOptions(sets ...MigrationSet) OpenOptions {
	return OpenOptions{Backend: ReplicatedBackend(), Extensions: sets}
}

// A maintenance open of a single member applies the core and extension
// schemas as serve does, runs none of serve's startup writes (an open
// terminal session stays open), creates no SQLite file, and hands the lease
// back on close (docs/adr/0107 decision 2).
func TestOpenMaintenanceMigratesASingleMember(t *testing.T) {
	ctx := dqliteTestContext(t)
	_, path := singleMember(t)
	released := 0
	opts := maintenanceOptions(quotaSet())
	opts.Release = func() { released++ }
	st, err := OpenMaintenance(ctx, path, bus.New(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := markers(t, st, "quota"); len(got) != 2 {
		t.Fatalf("extension steps = %+v, want 2", got)
	}
	if err := st.CheckCurrentSchema(ctx); err != nil {
		t.Fatalf("schema after maintenance: %v", err)
	}
	if open, err := st.OpenTerminalSessionCount(); err != nil || open != 1 {
		t.Fatalf("open terminal sessions = %d, %v; serve's startup write ran", open, err)
	}
	if _, err := OpenRuntime(ctx, path, bus.New(), ReplicatedBackend()); err == nil || !strings.Contains(err.Error(), "lock runtime database") {
		t.Fatalf("a server started beside the maintenance open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if released != 1 {
		t.Fatalf("released %d times", released)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a SQLite file appeared: %v", err)
	}
	served, err := OpenRuntimeWith(ctx, path, bus.New(), opts)
	if err != nil {
		t.Fatalf("serve after maintenance: %v", err)
	}
	served.Close()
}

// The refusals of a maintenance open, each before anything is created or
// started where the files decide it.
func TestOpenMaintenanceRefusals(t *testing.T) {
	t.Run("no database", func(t *testing.T) {
		ctx := dqliteTestContext(t)
		dir := t.TempDir()
		var none *NoDatabaseError
		if _, err := OpenMaintenance(ctx, filepath.Join(dir, "gpuworks.db"), bus.New(), maintenanceOptions()); !errors.As(err, &none) {
			t.Fatalf("err = %v", err)
		}
		if names := entries(t, dir); len(names) != 0 {
			t.Fatalf("created %v", names)
		}
		missing := filepath.Join(dir, "missing")
		if _, err := OpenMaintenance(ctx, filepath.Join(missing, "gpuworks.db"), bus.New(), maintenanceOptions()); !errors.As(err, &none) {
			t.Fatalf("missing data directory: %v", err)
		}
		if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("created the data directory: %v", err)
		}
	})

	t.Run("in use", func(t *testing.T) {
		ctx := dqliteTestContext(t)
		_, path := singleMember(t)
		served, err := OpenRuntime(ctx, path, bus.New(), ReplicatedBackend())
		if err != nil {
			t.Fatal(err)
		}
		defer served.Close()
		var inUse *DatabaseInUseError
		if _, err := OpenMaintenance(ctx, path, bus.New(), maintenanceOptions()); !errors.As(err, &inUse) {
			t.Fatalf("err = %v", err)
		}
		// Another account is refused before the lease: the refusal is
		// about the account, not the held lease.
		previous := effectiveUID
		effectiveUID = func() int { return os.Geteuid() + 4242 }
		defer func() { effectiveUID = previous }()
		var owner *DatabaseOwnerError
		if _, err := OpenMaintenance(ctx, path, bus.New(), maintenanceOptions()); !errors.As(err, &owner) {
			t.Fatalf("another account = %v, want *DatabaseOwnerError", err)
		}
	})

	t.Run("SQLite file", func(t *testing.T) {
		ctx := dqliteTestContext(t)
		_, path := singleMember(t)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var convert *SQLiteConversionRequiredError
		if _, err := OpenMaintenance(ctx, path, bus.New(), maintenanceOptions()); !errors.As(err, &convert) {
			t.Fatalf("err = %v", err)
		}
	})

	for _, marker := range []string{".join", ".maintenance"} {
		t.Run(marker, func(t *testing.T) {
			ctx := dqliteTestContext(t)
			_, path := singleMember(t)
			if err := os.Mkdir(path+marker, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenMaintenance(ctx, path, bus.New(), maintenanceOptions()); err == nil {
				t.Fatal("opened")
			}
		})
	}

	t.Run("unfinished restore", func(t *testing.T) {
		ctx := dqliteTestContext(t)
		dir, path := singleMember(t)
		if err := os.WriteFile(filepath.Join(dir, ".restore-in-progress"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenMaintenance(ctx, path, bus.New(), maintenanceOptions()); err == nil || !strings.Contains(err.Error(), "restoration is incomplete") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("second member", func(t *testing.T) {
		ctx := dqliteTestContext(t)
		_, path := singleMember(t)
		members := "- ID: 1\n  Address: 127.0.0.1:1\n- ID: 2\n  Address: 127.0.0.1:2\n"
		if err := os.WriteFile(filepath.Join(path+".dqlite", "cluster.yaml"), []byte(members), 0o600); err != nil {
			t.Fatal(err)
		}
		var member *ClusterMemberDatabaseError
		if _, err := OpenMaintenance(ctx, path, bus.New(), maintenanceOptions()); !errors.As(err, &member) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("transport identity", func(t *testing.T) {
		ctx := dqliteTestContext(t)
		_, path := singleMember(t)
		if err := os.WriteFile(filepath.Join(path+".dqlite", ".transport-required"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var member *ClusterMemberDatabaseError
		if _, err := OpenMaintenance(ctx, path, bus.New(), maintenanceOptions()); !errors.As(err, &member) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("empty native directory", func(t *testing.T) {
		ctx := dqliteTestContext(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "gpuworks.db")
		if err := os.Mkdir(path+".dqlite", 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenMaintenance(ctx, path, bus.New(), maintenanceOptions()); err == nil || !strings.Contains(err.Error(), "Raft metadata") {
			t.Fatalf("err = %v", err)
		}
		if names := entries(t, path+".dqlite"); len(names) != 0 {
			t.Fatalf("bootstrapped %v in an empty native directory", names)
		}
	})
}

// The owner check is relaxed only together with running the database
// process as the owner: serve, run as root on a database another account
// owns, is still refused (docs/adr/0107 decision 4).
func TestServeAsRootOnAnotherAccountsDatabaseIsStillRefused(t *testing.T) {
	ctx := dqliteTestContext(t)
	_, path := singleMember(t)
	if os.Geteuid() == 0 {
		t.Skip("needs a database that root does not own")
	}
	previous := effectiveUID
	effectiveUID = func() int { return 0 }
	defer func() { effectiveUID = previous }()
	if _, err := OpenRuntime(ctx, path, bus.New(), ReplicatedBackend()); err == nil || !strings.Contains(err.Error(), "directory owner") {
		t.Fatalf("serve as root on another account's database = %v", err)
	}
	if _, err := OpenRuntimeWith(ctx, path, bus.New(), OpenOptions{Backend: ReplicatedBackend()}); err == nil || !strings.Contains(err.Error(), "directory owner") {
		t.Fatalf("serve with options as root on another account's database = %v", err)
	}
}

// The read-only maintenance reads open a single member without migrating
// it, and report a server holding it with a code.
func TestMaintenanceReadsOfASingleMember(t *testing.T) {
	ctx := dqliteTestContext(t)
	_, path := singleMember(t)
	// serve records the core's markers; reading them proves the replicated
	// database itself was read, not taken for an empty one.
	markers, err := ReadPluginMarkersWith(ctx, path, OpenOptions{Backend: ReplicatedBackend()})
	if err != nil || len(markers) == 0 {
		t.Fatalf("markers = %+v, %v", markers, err)
	}
	items := ReadUninstallInventoryWith(ctx, path, OpenOptions{Backend: ReplicatedBackend()})
	if len(items) < 5 {
		t.Fatalf("inventory = %+v", items)
	}
	for _, item := range items {
		if item.ID == "server.database" || item.Status == uninstallcheck.Unknown {
			t.Fatalf("inventory item %+v", item)
		}
	}
	served, err := OpenRuntime(ctx, path, bus.New(), ReplicatedBackend())
	if err != nil {
		t.Fatal(err)
	}
	defer served.Close()
	items = ReadUninstallInventoryWith(ctx, path, OpenOptions{Backend: ReplicatedBackend()})
	if len(items) != 1 || items[0].Code != messages.ErrorUninstallDatabaseInUse {
		t.Fatalf("inventory beside a server = %+v", items)
	}
}
