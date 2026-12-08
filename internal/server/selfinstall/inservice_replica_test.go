package selfinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/filelock"
)

var guardNow = time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)

// stageReplica stages a console upgrade from v1.0.0 to v2.0.0 on a single
// member of the replicated database.
func stageReplica(t *testing.T) (*harness, InServiceUpgrade, map[string]string) {
	t.Helper()
	h := newHarness(t, t.TempDir())
	h.writeExistingInstall("v1.0.0")
	h.replicaOnly()
	archive := h.writeArchive("v2.0.0", []byte("new binary"))
	up, err := h.installer.StageSelectedInService(context.Background(), "v1.0.0", openArchive(t, archive),
		InServiceDatabase{Replicated: true, Snapshot: func(string) error { t.Fatal("a live snapshot was taken of the replicated database"); return nil }},
		"admin", "", "attempt-1")
	if err != nil {
		t.Fatal(err)
	}
	// Written between staging and the restart: the snapshot must hold it.
	writeFile(t, filepath.Join(replicaDir(h.layout), "0000000000000005-0000000000000006"), "written before the restart", 0o600)
	return h, up, readReplica(t, h.layout)
}

func (h *harness) guard(running string) (StartGuard, error) {
	return guardStartWith(h.layout, running, ModeSystemd, guardNow, h.deps)
}

// GWKS-605: staging on the replicated database takes no live copy and marks
// the snapshot as waiting for the database.
func TestStageInServiceOnTheReplicaDefersTheDatabase(t *testing.T) {
	h, up, _ := stageReplica(t)
	pending := pendingOf(t, h.layout)
	if pending == nil || !pending.ReplicaPending || pending.Backup != up.Backup {
		t.Fatalf("marker = %+v", pending)
	}
	for name := range readArchive(t, up.Backup) {
		if strings.HasPrefix(name, "data/gpuworks.db") {
			t.Fatalf("staging archived %s", name)
		}
	}
	if got := strings.Join(archiveOrder(t, up.Backup), " "); got != "data/master.key server.yaml bin/gpuworks" {
		t.Fatalf("members = %s", got)
	}
}

// A release that speaks protocol 1 would never copy the replica in, so it is
// refused over the replicated database before anything changes; on SQLite it
// is still accepted.
func TestStageInServiceRequiresProtocol2OnTheReplica(t *testing.T) {
	for _, replicated := range []bool{true, false} {
		h := newHarness(t, t.TempDir())
		h.writeExistingInstall("v1.0.0")
		if replicated {
			h.replicaOnly()
		} else {
			h.prepareInServiceDatabase()
		}
		archive := h.writeArchive("v2.0.0", []byte("new binary"))
		h.run.mu.Lock()
		h.run.output[h.installer.stagedBinary()+" "+ConsoleUpgradeProtocolCommand] = "1\n"
		h.run.mu.Unlock()
		_, err := h.installer.StageSelectedInService(context.Background(), "v1.0.0", openArchive(t, archive),
			InServiceDatabase{Replicated: replicated, Snapshot: writeSnapshot("live")}, "admin", "", "")
		var protocolErr *ConsoleProtocolError
		if replicated {
			if !errors.As(err, &protocolErr) || protocolErr.Required != 2 || protocolErr.Release != "v2.0.0" || !strings.Contains(err.Error(), "gpuworks upgrade --archive") {
				t.Fatalf("replica: err = %v", err)
			}
			if readFile(t, h.layout.Binary()) != "old binary" || pendingOf(t, h.layout) != nil || len(snapshotsIfAny(t, h.layout.BackupsDir)) != 0 {
				t.Fatal("a refused staging changed something")
			}
			continue
		}
		if err != nil {
			t.Fatalf("SQLite: err = %v", err)
		}
	}
}

// The first start counts itself, then copies the stopped replica into the
// snapshot; when the new release then fails its starts, the rollback brings
// back the replica as it was when the previous server stopped.
func TestConsoleUpgradeRollsBackTheReplica(t *testing.T) {
	h, up, before := stageReplica(t)
	guard, err := h.guard("v2.0.0")
	if err != nil || guard.Pending == nil || guard.Pending.Starts != 1 || guard.Pending.ReplicaPending || guard.RolledBack {
		t.Fatalf("first start = %+v, %v", guard, err)
	}
	if p := pendingOf(t, h.layout); p.ReplicaPending || p.Starts != 1 {
		t.Fatalf("marker = %+v", p)
	}
	order := archiveOrder(t, up.Backup)
	if order[0] != "data/gpuworks.db.dqlite/" || order[len(order)-1] != "bin/gpuworks" {
		t.Fatalf("members = %v", order)
	}
	// The new release migrates the replica and keeps failing.
	writeFile(t, filepath.Join(replicaDir(h.layout), "metadata1"), "migrated", 0o600)
	writeFile(t, filepath.Join(h.layout.DataDir, "gpuworks.db"), "stray", 0o600)
	for start := 2; start <= maxUpgradeStarts; start++ {
		if guard, err := h.guard("v2.0.0"); err != nil || guard.RolledBack {
			t.Fatalf("start %d = %+v, %v", start, guard, err)
		}
	}
	guard, err = h.guard("v2.0.0")
	if err != nil || !guard.RolledBack {
		t.Fatalf("rollback start = %+v, %v", guard, err)
	}
	assertRestored(t, h, before)
	if pendingOf(t, h.layout) != nil {
		t.Fatal("the marker survived the rollback")
	}
}

// A start that dies in the middle of the copy has already been counted, so
// the release cannot loop forever: once the starts run out with the copy
// never done, the binary, key and config go back and the database, never
// opened, stays.
func TestConsoleUpgradeCountsTheStartBeforeTheCopy(t *testing.T) {
	h, _, before := stageReplica(t)
	held, err := filelock.Acquire(filepath.Join(h.layout.DataDir, helperLockName))
	if err != nil {
		t.Fatal(err)
	}
	// The copy is refused while the database process holds its lock; that is
	// the copy-failure path, taken at once.
	guard, err := h.guard("v2.0.0")
	_ = held()
	if err != nil || !guard.RolledBack {
		t.Fatalf("copy failure = %+v, %v", guard, err)
	}
	if got := readFile(t, h.layout.Binary()); got != "old binary" {
		t.Fatalf("binary = %q", got)
	}
	if got := readReplica(t, h.layout); !sameFiles(got, before) {
		t.Fatal("the replica changed although it was never opened")
	}
	entries, _ := ReadHistory(h.layout.HistoryPath())
	if len(entries) != 1 || !entries[0].ConfirmedRollback() || !strings.Contains(entries[0].Error, "snapshot of the replicated database did not complete") {
		t.Fatalf("history = %+v", entries)
	}

	// A crash in the middle of the copy: the start counted, the flag stays.
	h2, _, before2 := stageReplica(t)
	marker := pendingOf(t, h2.layout)
	marker.Starts = maxUpgradeStarts
	if err := writePending(h2.layout, *marker); err != nil {
		t.Fatal(err)
	}
	guard, err = h2.guard("v2.0.0")
	if err != nil || !guard.RolledBack {
		t.Fatalf("starts used up with the copy pending = %+v, %v", guard, err)
	}
	if got := readFile(t, h2.layout.Binary()); got != "old binary" {
		t.Fatalf("binary = %q", got)
	}
	if got := readReplica(t, h2.layout); !sameFiles(got, before2) {
		t.Fatal("the replica changed although it was never opened")
	}
}

// A crash between the rewritten archive's rename and clearing the flag makes
// the next start copy again from the rewritten archive: it still holds one
// replica.
func TestConsoleUpgradeCopiesTheReplicaOnceWhenRepeated(t *testing.T) {
	h, up, _ := stageReplica(t)
	if err := h.installer.completeReplicaSnapshot(up.Backup); err != nil {
		t.Fatal(err)
	}
	if _, err := h.guard("v2.0.0"); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, name := range archiveOrder(t, up.Backup) {
		seen[name]++
		if seen[name] > 1 {
			t.Fatalf("%s is in the archive twice", name)
		}
	}
	if seen["data/gpuworks.db.dqlite/metadata1"] != 1 || seen["bin/gpuworks"] != 1 {
		t.Fatalf("members = %v", seen)
	}
}

// The database is not opened after a guard error while the snapshot lacks the
// replica: the copy failed and so did the rollback.
func TestGuardStartHoldsTheDatabaseWhenTheRollbackFails(t *testing.T) {
	h, up, _ := stageReplica(t)
	held, err := filelock.Acquire(filepath.Join(h.layout.DataDir, helperLockName))
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	if err := os.Remove(up.Backup); err != nil {
		t.Fatal(err)
	}
	guard, err := h.guard("v2.0.0")
	if err == nil || !guard.Hold || guard.RolledBack {
		t.Fatalf("guard = %+v, %v", guard, err)
	}
}

// A marker discarded as another release's that never got its database takes
// its incomplete snapshot with it.
func TestGuardStartDiscardsAnIncompleteReplicaSnapshot(t *testing.T) {
	h, up, _ := stageReplica(t)
	guard, err := h.guard("v3.0.0")
	if err != nil || guard.Discarded == nil {
		t.Fatalf("guard = %+v, %v", guard, err)
	}
	if _, err := os.Stat(up.Backup); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the snapshot without a database is still kept")
	}
}

// docs/adr/0108 decision 7: every start finishes a journaled restore first,
// whichever binary it is; a console rollback is then recorded and the marker
// goes, and the start exits so the restored binary runs.
func TestGuardStartFinishesAnInterruptedRestore(t *testing.T) {
	for _, step := range []string{stepJournal, stepSwapped, stepData, stepBinary, stepCleaned} {
		t.Run(step, func(t *testing.T) {
			h, up, before := stageReplica(t)
			if _, err := h.guard("v2.0.0"); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(replicaDir(h.layout), "metadata1"), "migrated", 0o600)
			marker := pendingOf(t, h.layout)
			marker.Starts = maxUpgradeStarts
			if err := writePending(h.layout, *marker); err != nil {
				t.Fatal(err)
			}
			crashAt(t, step)
			if guard, err := h.guard("v2.0.0"); err == nil || !guard.Hold {
				t.Fatalf("interrupted rollback = %+v, %v", guard, err)
			}
			restoreCrash = nil
			running := "v2.0.0"
			if step == stepBinary || step == stepCleaned {
				running = "v1.0.0"
			}
			guard, err := h.guard(running)
			if err != nil || !guard.RolledBack || guard.Finished != up.Backup {
				t.Fatalf("finishing start = %+v, %v", guard, err)
			}
			assertRestored(t, h, before)
			if pendingOf(t, h.layout) != nil {
				t.Fatal("the marker survived")
			}
			// The injected failure returned, so it recorded a failed restore; a
			// killed process records nothing. Either way the last entry is the
			// completed rollback.
			if entries, _ := ReadHistory(h.layout.HistoryPath()); len(entries) == 0 || !entries[len(entries)-1].ConfirmedRollback() {
				t.Fatalf("history = %+v", entries)
			}
			if guard, err := h.guard("v1.0.0"); err != nil || guard.RolledBack || guard.Pending != nil {
				t.Fatalf("next start = %+v, %v", guard, err)
			}
		})
	}
}

// A restore marker the guard did not write is left for the store to refuse.
func TestGuardStartLeavesAForeignMarker(t *testing.T) {
	h, _, _ := stageReplica(t)
	marker := filepath.Join(h.layout.DataDir, RestorePendingFile)
	writeFile(t, marker, "", 0o600)
	guard, err := h.guard("v2.0.0")
	if err != nil || guard.Pending != nil || guard.RolledBack {
		t.Fatalf("guard = %+v, %v", guard, err)
	}
	if got := readFile(t, marker); got != "" {
		t.Fatal("the marker was rewritten")
	}
	if p := pendingOf(t, h.layout); p == nil || p.Starts != 0 || !p.ReplicaPending {
		t.Fatalf("marker = %+v; nothing may change", p)
	}
}

// A marker written before replica_pending existed reads as false.
func TestPendingUpgradeWithoutTheReplicaFlag(t *testing.T) {
	h := newHarness(t, t.TempDir())
	if err := os.MkdirAll(h.layout.TmpDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, h.layout.PendingUpgradePath(), `{"from":"v1.0.0","to":"v2.0.0","backup":"/b.tar.gz","started_at":"x","starts":1}`, 0o600)
	if p := pendingOf(t, h.layout); p == nil || p.ReplicaPending || p.Starts != 1 {
		t.Fatalf("marker = %+v", p)
	}
}

// killAt makes the process "die" at step: the seam panics, and the test
// recovers as if the service manager had started the binary again.
type killed struct{ step string }

func killAt(t *testing.T, step string) {
	t.Helper()
	restoreCrash = func(at string) error {
		if at == step {
			panic(killed{at})
		}
		return nil
	}
	t.Cleanup(func() { restoreCrash = nil })
}

func (h *harness) guardKilled(running string) (died bool, guard StartGuard, err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(killed); !ok {
				panic(r)
			}
			died = true
		}
	}()
	guard, err = h.guard(running)
	return false, guard, err
}

// docs/adr/0108 decision 5: the start is on disk before the copy begins. A
// release killed in the middle of every copy therefore uses up its starts and
// is rolled back, instead of being restarted forever.
func TestConsoleUpgradeKilledDuringEveryCopyRunsOutOfStarts(t *testing.T) {
	h, _, before := stageReplica(t)
	killAt(t, stepReplicaCopying)
	for start := 1; start <= maxUpgradeStarts; start++ {
		died, guard, err := h.guardKilled("v2.0.0")
		if !died {
			t.Fatalf("start %d was not killed: %+v, %v", start, guard, err)
		}
		marker := pendingOf(t, h.layout)
		if marker == nil || marker.Starts != start || !marker.ReplicaPending {
			t.Fatalf("after the kill at start %d the marker on disk is %+v; want starts=%d and replica_pending", start, marker, start)
		}
	}
	died, guard, err := h.guardKilled("v2.0.0")
	if died || err != nil || !guard.RolledBack {
		t.Fatalf("the start after the last = died %v, %+v, %v", died, guard, err)
	}
	if got := readFile(t, h.layout.Binary()); got != "old binary" {
		t.Fatalf("binary = %q", got)
	}
	if got := readReplica(t, h.layout); !sameFiles(got, before) {
		t.Fatal("the replica changed although it was never opened")
	}
	entries, _ := ReadHistory(h.layout.HistoryPath())
	if len(entries) != 1 || !entries[0].ConfirmedRollback() || !strings.Contains(entries[0].Error, "never completed") {
		t.Fatalf("history = %+v", entries)
	}
}

// Killed after the rewritten archive is in place and before the marker says
// so, the next start copies again from the rewritten archive: one replica.
func TestConsoleUpgradeKilledAfterTheCopyCopiesOnce(t *testing.T) {
	h, up, _ := stageReplica(t)
	killAt(t, stepReplicaCopied)
	if died, _, _ := h.guardKilled("v2.0.0"); !died {
		t.Fatal("not killed")
	}
	if p := pendingOf(t, h.layout); !p.ReplicaPending || p.Starts != 1 {
		t.Fatalf("marker = %+v", p)
	}
	restoreCrash = nil
	if guard, err := h.guard("v2.0.0"); err != nil || guard.Pending == nil || guard.Pending.ReplicaPending {
		t.Fatalf("next start = %+v, %v", guard, err)
	}
	seen := map[string]int{}
	for _, name := range archiveOrder(t, up.Backup) {
		if seen[name]++; seen[name] > 1 {
			t.Fatalf("%s is in the archive twice", name)
		}
	}
}
