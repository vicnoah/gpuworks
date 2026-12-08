package store

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/uninstallcheck"
)

// changingInventoryDatabase is a WAL database with one node, whose WAL keeps
// every write (no checkpoint), and a second connection that writes to it the
// way a running server would.
func changingInventoryDatabase(t *testing.T) (string, *sql.DB) {
	t.Helper()
	_, path := migratedInventoryStore(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, query := range []string{`PRAGMA journal_mode=WAL`, `PRAGMA wal_autocheckpoint=0`, `INSERT INTO nodes (id, uuid, name, state, token) VALUES (1,'node','changing','online','secret')`} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	return path, db
}

// useSnapshotCopied runs hook between the snapshot's copy and its second read
// for this test.
func useSnapshotCopied(t *testing.T, hook func()) {
	t.Helper()
	prev := uninstallSnapshotCopied
	uninstallSnapshotCopied = hook
	t.Cleanup(func() { uninstallSnapshotCopied = prev })
}

// A database that changes after the snapshot copied it and before the second
// read compares the copy is unknown, never the stale copy's inventory, and the
// private copy is removed. The change is made at that moment every run; a
// writer racing the snapshot from outside only sometimes lands there
// (GWKS-701).
func TestUninstallInventoryOfADatabaseChangedWhileSnapshottingIsUnknown(t *testing.T) {
	path, db := changingInventoryDatabase(t)
	snapshots := t.TempDir()
	t.Setenv("TMPDIR", snapshots)
	changed := 0
	useSnapshotCopied(t, func() {
		changed++
		if _, err := db.Exec(`UPDATE nodes SET name='changed-mid-snapshot' WHERE id=1`); err != nil {
			t.Errorf("change the database mid-snapshot: %v", err)
		}
	})
	items := ReadUninstallInventory(context.Background(), path)
	if changed != 1 {
		t.Fatalf("the database was changed %d times mid-snapshot, want 1", changed)
	}
	if len(items) != 1 || items[0].ID != "server.database" || items[0].Status != uninstallcheck.Unknown {
		t.Fatalf("a database changed mid-snapshot gave %+v, want only server.database unknown", items)
	}
	entries, err := os.ReadDir(snapshots)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the failed snapshot leaked: entries=%v err=%v", entries, err)
	}
}

// The same database, written before the snapshot and not during it, is read:
// the unknown above comes from the change mid-snapshot, not from the fixture.
func TestUninstallInventoryOfADatabaseWrittenBeforeTheSnapshotIsRead(t *testing.T) {
	path, db := changingInventoryDatabase(t)
	if _, err := db.Exec(`UPDATE nodes SET name='changed-before' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	snapshots := t.TempDir()
	t.Setenv("TMPDIR", snapshots)
	copied := false
	useSnapshotCopied(t, func() { copied = true })
	items := inventoryByID(ReadUninstallInventory(context.Background(), path))
	if !copied {
		t.Fatal("the snapshot never reached its second read")
	}
	// Every persisted node is unknown (its live status is unverified), so
	// the read shows in the details: the snapshot holds the write made before
	// it, which is still only in the WAL.
	node, ok := items["server.nodes"]
	if !ok || len(node.Details) != 1 || !strings.Contains(node.Details[0], `name="changed-before"`) {
		t.Fatalf("server.nodes = %+v (present %v), want the node as written before the snapshot", node, ok)
	}
	if _, unknown := items["server.database"]; unknown {
		t.Fatalf("an unchanged database was unknown: %+v", items["server.database"])
	}
	entries, err := os.ReadDir(snapshots)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the snapshot leaked after the read: entries=%v err=%v", entries, err)
	}
}
