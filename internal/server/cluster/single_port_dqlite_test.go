//go:build linux && dqlite

package cluster

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/filelock"
)

// A new single-member database listens on a port above the kernel's
// ephemeral range, so no outbound connection or port-0 listener on the host
// can take it between the server choosing it and the database process
// binding it ("failed to set bind address"), and its reservation is released
// once the process listens.
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 GPUWORKS_DQLITE_CLIENT=upstream CGO_ENABLED=0 go test -tags dqlite,nosqlite3 -run '^TestANewSingleDatabaseListensOutsideTheEphemeralRange$' ./internal/server/cluster/
func TestANewSingleDatabaseListensOutsideTheEphemeralRange(t *testing.T) {
	requireDatabaseHelper(t)
	locks := t.TempDir()
	oldDir := databasePortLockDir
	databasePortLockDir = func() string { return locks }
	t.Cleanup(func() { databasePortLockDir = oldDir })
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	db, err := OpenSingleDatabase(ctx, t.TempDir(), "gpuworks.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	port := portOf(t, db.Address)
	low, high := ephemeralPorts()
	if port <= high || port < databasePortFloor {
		t.Fatalf("the database listens on %s, not above the ephemeral range %d-%d and the floor %d", db.Address, low, high, databasePortFloor)
	}
	// Two facts, checked apart: the reservation was released once the
	// process listened (its lock file can be taken), and the process holds
	// the port (the listen check refuses it, which a held lock would hide).
	unlock, err := filelock.Acquire(databasePortLock(port))
	if err != nil {
		t.Fatalf("the reservation of %s is still held after the database opened: %v", db.Address, err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	if address, release, err := tryDatabasePort(port); err == nil {
		release()
		t.Fatalf("reserved %s again, on which the database should listen", address)
	} else if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("%s was refused for another reason than being in use: %v", db.Address, err)
	}
}
