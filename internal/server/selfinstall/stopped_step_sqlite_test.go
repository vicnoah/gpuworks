package selfinstall

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// readOnlySQLiteStep is a stopped-service step whose Check opens the main
// database read-only and reads it, as the conversion step's real Check does
// (mode=ro, busy_timeout). That open rewrites -shm and, after a clean close,
// creates an empty -wal: metadata a fingerprint must not mistake for data.
type readOnlySQLiteStep struct {
	fakeStoppedStep
}

func (r *readOnlySQLiteStep) Check(ctx context.Context, run Runner, layout Layout) (bool, error) {
	u := url.URL{Scheme: "file", Path: filepath.Join(layout.DataDir, "gpuworks.db")}
	q := url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(5000)"}}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return false, err
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master").Scan(&n); err != nil {
		return false, err
	}
	return r.fakeStoppedStep.Check(ctx, run, layout)
}

// realSQLiteInstall replaces the fixture database with a real SQLite file in
// WAL mode, closed cleanly.
func realSQLiteInstall(t *testing.T, h *harness) {
	t.Helper()
	path := filepath.Join(h.layout.DataDir, "gpuworks.db")
	_ = os.Remove(path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"PRAGMA journal_mode=WAL", "CREATE TABLE nodes (name TEXT)", "INSERT INTO nodes VALUES ('gpu-1')"} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// A rerun of the same build after a failed Apply, with a Check that really
// opens the database read-only: the read-only opens touched -shm and -wal
// but changed no data, so the rerun still names the first run's snapshot.
func TestInstallRerunWithARealReadOnlyCheckNamesTheFirstSnapshot(t *testing.T) {
	step := &readOnlySQLiteStep{fakeStoppedStep{pending: true, failApp: errors.New("conversion failed")}}
	h := newHarness(t, t.TempDir())
	h.writeExistingInstall("v1.0.0")
	h.users[DefaultServiceUser] = true
	realSQLiteInstall(t, h)
	h.installSelf("new binary")
	step.t, step.h = t, h
	h.installer.WithServiceStoppedSteps(step)
	req := h.quiet()
	req.Addr, req.AddrSet = "", false
	req.ServiceUser = DefaultServiceUser

	_, firstErr := h.installer.Install(context.Background(), req)
	if firstErr == nil {
		t.Fatal("first run succeeded")
	}
	first := onlyBackup(t, h.layout.BackupsDir, firstErr)
	h.now = h.now.Add(time.Hour)
	time.Sleep(10 * time.Millisecond) // a later mtime for anything the opens touch

	_, err := h.installer.Install(context.Background(), req)
	if err == nil || !strings.Contains(err.Error(), "restore the snapshot "+first) {
		t.Fatalf("err = %v, want %s", err, first)
	}
}

// The exact file effects measured on ext4, without a driver: a 0-byte -wal
// appears and -shm's mtime moves. Neither is a change of data.
func TestInstallRerunIgnoresAnEmptyWALAndAMovedSHM(t *testing.T) {
	h, req, _, first := failedFirstRun(t, true)
	writeFile(t, filepath.Join(h.layout.DataDir, "gpuworks.db-wal"), "", 0o600)
	shm := filepath.Join(h.layout.DataDir, "gpuworks.db-shm")
	writeFile(t, shm, "index", 0o600)
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(shm, later, later); err != nil {
		t.Fatal(err)
	}

	_, err := h.installer.Install(context.Background(), req)
	if err == nil || !strings.Contains(err.Error(), "restore the snapshot "+first) {
		t.Fatalf("err = %v, want %s", err, first)
	}
}

// Apply succeeded but the service did not start: the next run has no work,
// and the record (whose snapshot is still the way back) stays until a run
// completes with a healthy service.
func TestInstallKeepsTheRecordWhileTheServiceHasNotStartedHealthy(t *testing.T) {
	step := &fakeStoppedStep{pending: true}
	h, req := existingWithStep(t, step)
	h.run.fail["sudo systemctl restart gpuworks"] = errors.New("unit failed to start")
	if _, err := h.installer.Install(context.Background(), req); err == nil {
		t.Fatal("install succeeded with a service that does not start")
	}
	record := filepath.Join(h.layout.DataDir, pendingInstallName)
	step.pending = false
	if _, err := h.installer.Install(context.Background(), req); err == nil {
		t.Fatal("rerun succeeded with a service that does not start")
	}
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("the record was dropped before a healthy start: %v", err)
	}
	delete(h.run.fail, "sudo systemctl restart gpuworks")
	h.mustInstall(req)
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("the record outlived a healthy run: %v", err)
	}
}
