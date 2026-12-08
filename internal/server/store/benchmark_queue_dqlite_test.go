//go:build linux && dqlite

package store

import (
	"os"
	"path/filepath"
	"testing"

	dqlitedriver "github.com/canonical/go-dqlite/v3/driver"

	"gpuworks.ai/gpuworks/internal/server/bus"
)

// On the replicated store the create's read and insert share one write
// transaction too, so concurrent creates still admit one run per origin.
//
//	GPUWORKS_DQLITE_BIN=<helper> go test -tags dqlite ./internal/server/store -run TestReplicatedConcurrentCreatesAdmitOneRunPerOrigin
func TestReplicatedConcurrentCreatesAdmitOneRunPerOrigin(t *testing.T) {
	ctx := dqliteTestContext(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := OpenRuntimeWith(ctx, filepath.Join(dir, "gpuworks.db"), bus.New(), OpenOptions{Backend: ReplicatedBackend()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	checkConcurrentCreatesAdmitOne(t, st)
}

// On the replicated store a create whose write finds the leader's writer busy
// (go-dqlite's failure response with SQLITE_BUSY, which the driver does not
// retry) is retried whole too.
//
//	GPUWORKS_DQLITE_BIN=<helper> go test -tags dqlite ./internal/server/store -run TestReplicatedCreateBenchmarkRunRetriesABusyWriter
func TestReplicatedCreateBenchmarkRunRetriesABusyWriter(t *testing.T) {
	ctx := dqliteTestContext(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := OpenRuntimeWith(ctx, filepath.Join(dir, "gpuworks.db"), bus.New(), OpenOptions{Backend: ReplicatedBackend()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	checkCreateRetriesABusyWriter(t, st, dqlitedriver.Error{Code: dqlitedriver.ErrBusy, Message: "database is locked"})
}
