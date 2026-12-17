package selfinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// preflightCall is the start preflight the fake runner recorded, if any.
func preflightCall(h *harness) (Command, bool) {
	h.run.mu.Lock()
	defer h.run.mu.Unlock()
	for _, c := range h.run.calls {
		if c.String() == h.preflightKey() {
			return c, true
		}
	}
	return Command{}, false
}

// assertNothingChanged checks a refused console upgrade left the installation
// as it was: the old binary, no marker, no backup.
func assertNothingChanged(t *testing.T, h *harness) {
	t.Helper()
	if got := readFile(t, h.layout.Binary()); got != "old binary" {
		t.Fatalf("binary = %q", got)
	}
	if pendingOf(t, h.layout) != nil {
		t.Fatal("a refused upgrade left a marker")
	}
	if backups, _ := filepath.Glob(filepath.Join(h.layout.BackupsDir, "*.tar.gz")); len(backups) != 0 {
		t.Fatalf("a refused upgrade made a backup: %v", backups)
	}
}

// A release that speaks protocol 3 is started once, as the service would
// start it (the running server's arguments) with the preflight variable,
// before anything is changed; only one that gets to its start guard is
// installed, and the marker then names the data directory for its early
// start count.
func TestStageInServiceStartsTheNewReleaseOnceBeforeItStops(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.writeExistingInstall("v1.0.0")
	h.prepareInServiceDatabase()
	archive := h.writeArchive("v2.0.0", []byte("new binary"))

	if _, err := h.installer.StageInService(context.Background(), "v1.0.0", openArchive(t, archive), writeSnapshot("db"), "admin"); err != nil {
		t.Fatal(err)
	}
	call, ok := preflightCall(h)
	if !ok {
		t.Fatal("the new release was not started before the upgrade")
	}
	if !slices.Equal(call.Args, h.deps.ServeArgs) || !slices.Contains(call.Env, StartPreflightEnv+"=1") {
		t.Fatalf("preflight = %+v, want the server's arguments %v with %s=1", call, h.deps.ServeArgs, StartPreflightEnv)
	}
	if pending := pendingOf(t, h.layout); pending == nil || pending.DataDir != h.layout.DataDir {
		t.Fatalf("pending = %+v, want data_dir %s", pending, h.layout.DataDir)
	}
}

// A release that does not get to its start guard is refused with what it
// printed, and nothing is changed: the running server keeps serving.
func TestStageInServiceRefusesAReleaseThatDoesNotGetToItsGuard(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(h *harness)
		detail  string
	}{
		// The real causes (a flag, the configuration, a panic while it
		// initialises) run the real serve in cli's
		// TestConsoleUpgradeStartPreflightMatrix; here, any failed exit.
		"exits non-zero": {
			prepare: func(h *harness) { h.run.fail[h.preflightKey()] = errors.New("exit status 2") },
			detail:  "exit status 2",
		},
		"exits 0 without getting to the guard": {
			prepare: func(h *harness) { h.run.output[h.preflightKey()] = "usage: gpuworks serve [flags]\n" },
			detail:  "exited before its start guard",
		},
		"the server's arguments are not known": {
			prepare: func(h *harness) {
				h.deps.ServeArgs = nil
				h.installer = New(h.layout, h.deps, h.io).WithSystemdSearchPaths(h.searchPaths...)
			},
			detail: "arguments are not known",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, t.TempDir())
			h.writeExistingInstall("v1.0.0")
			h.prepareInServiceDatabase()
			archive := h.writeArchive("v2.0.0", []byte("new binary"))
			tc.prepare(h)
			_, err := h.installer.StageInService(context.Background(), "v1.0.0", openArchive(t, archive), writeSnapshot("db"), "admin")
			var refused *StartPreflightError
			if !errors.As(err, &refused) || refused.Release != "v2.0.0" || !strings.Contains(refused.Detail, tc.detail) {
				t.Fatalf("err = %v, want a StartPreflightError naming %q", err, tc.detail)
			}
			assertNothingChanged(t, h)
		})
	}
}

// A release from before the preflight (protocol 1 or 2) is never started
// early - it would serve for real - and is installed as before.
func TestStageInServiceSkipsThePreflightOfAnEarlierRelease(t *testing.T) {
	for _, protocol := range []int{consoleProtocolSQLite, ConsoleProtocolReplica} {
		t.Run(strconv.Itoa(protocol), func(t *testing.T) {
			h := newHarness(t, t.TempDir())
			h.writeExistingInstall("v1.0.0")
			h.prepareInServiceDatabase()
			archive := h.writeArchive("v2.0.0", []byte("new binary"))
			h.run.output[h.installer.stagedBinary()+" "+ConsoleUpgradeProtocolCommand] = strconv.Itoa(protocol) + "\n"
			h.run.fail[h.preflightKey()] = errors.New("must not run")
			if _, err := h.installer.StageInService(context.Background(), "v1.0.0", openArchive(t, archive), writeSnapshot("db"), "admin"); err != nil {
				t.Fatal(err)
			}
			if _, ran := preflightCall(h); ran {
				t.Fatal("a release from before the preflight was started early")
			}
			if got := readFile(t, h.layout.Binary()); got != "new binary" {
				t.Fatalf("binary = %q", got)
			}
		})
	}
}

// lockRecorder is the server lock as the early count takes it.
type lockRecorder struct {
	dirs     []string
	held     bool
	released int
	err      error
}

func (l *lockRecorder) lock(dataDir string) (func(), error) {
	if l.err != nil {
		return nil, l.err
	}
	l.dirs = append(l.dirs, dataDir)
	l.held = true
	return func() { l.held = false; l.released++ }, nil
}

func countEarly(h *harness, running string, l *lockRecorder) (EarlyStart, error) {
	return countStartEarly(h.layout.ConfigPath(), running, ModeSystemd, time.Date(2026, 10, 11, 3, 0, 0, 0, time.UTC), l.lock,
		Deps{LookupGroup: credentialGroupFixture})
}

// The new release counts its start before it reads its configuration, so a
// release that never gets to its guard still uses up its starts, and the
// start after the last one restores the previous release - under the server
// lock of the data directory the marker names.
func TestCountStartEarlyRollsBackAReleaseThatNeverGetsToItsGuard(t *testing.T) {
	h, up := stageForGuard(t)
	l := &lockRecorder{}
	for start := 1; start <= maxUpgradeStarts; start++ {
		early, err := countEarly(h, "v2.0.0", l)
		if err != nil || !early.Counted || early.Guard != nil {
			t.Fatalf("start %d: early = %+v, %v", start, early, err)
		}
		if p := pendingOf(t, h.layout); p == nil || p.Starts != start {
			t.Fatalf("start %d: pending = %+v", start, p)
		}
	}
	early, err := countEarly(h, "v2.0.0", l)
	if err != nil || early.Guard == nil || !early.Guard.RolledBack {
		t.Fatalf("the start after the last: early = %+v, %v", early, err)
	}
	if got := readFile(t, h.layout.Binary()); got != "old binary" {
		t.Fatalf("binary after rollback = %q", got)
	}
	if got := readFile(t, filepath.Join(h.layout.DataDir, "gpuworks.db")); got != "pre-upgrade database" {
		t.Fatalf("database after rollback = %q", got)
	}
	if pendingOf(t, h.layout) != nil {
		t.Fatal("the marker survived the rollback")
	}
	entries, err := ReadHistory(h.layout.HistoryPath())
	if err != nil || len(entries) != 1 || !entries[0].ConfirmedRollback() || entries[0].Backup != up.Backup {
		t.Fatalf("history = %+v, %v", entries, err)
	}
	if len(l.dirs) != maxUpgradeStarts+1 || l.dirs[0] != h.layout.DataDir || l.held || l.released != len(l.dirs) {
		t.Fatalf("lock = %+v, want it taken on %s and released each time", l, h.layout.DataDir)
	}
}

// A start the early count counted is not counted again by the guard: the
// release still gets maxUpgradeStarts starts, not half of them.
func TestTheGuardDoesNotCountAnEarlyCountedStartAgain(t *testing.T) {
	h, _ := stageForGuard(t)
	now := time.Date(2026, 10, 11, 3, 0, 0, 0, time.UTC)
	for start := 1; start <= maxUpgradeStarts; start++ {
		early, err := countEarly(h, "v2.0.0", &lockRecorder{})
		if err != nil || !early.Counted {
			t.Fatalf("start %d: early = %+v, %v", start, early, err)
		}
		guard, err := guardStartPolicy(h.layout, "v2.0.0", ModeSystemd, now, Deps{LookupGroup: credentialGroupFixture}, StartPolicy{Counted: true})
		if err != nil || guard.RolledBack || guard.Pending == nil || guard.Pending.Starts != start {
			t.Fatalf("start %d: guard = %+v, %v", start, guard, err)
		}
	}
}

// What the early count leaves to the guard, untouched: no marker, a marker
// for another release (the guard discards it), a marker from a release
// before the early count (no data directory: the count would not know where
// to restore), a half-done restore, and a preflight, which is not a start.
func TestCountStartEarlyLeavesToTheGuard(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(t *testing.T, h *harness)
		running string
	}{
		"another release starts": {running: "v3.0.0"},
		"a marker without the data directory": {running: "v2.0.0", prepare: func(t *testing.T, h *harness) {
			p := pendingOf(t, h.layout)
			p.DataDir = ""
			if err := writePending(h.layout, *p); err != nil {
				t.Fatal(err)
			}
		}},
		"a restore is half done": {running: "v2.0.0", prepare: func(t *testing.T, h *harness) {
			if err := createRestoreJournal(h.layout.DataDir, "/elsewhere/backup.tar.gz"); err != nil {
				t.Fatal(err)
			}
		}},
		"a preflight": {running: "v2.0.0", prepare: func(t *testing.T, _ *harness) { t.Setenv(StartPreflightEnv, "1") }},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := stageForGuard(t)
			if tc.prepare != nil {
				tc.prepare(t, h)
			}
			before, _ := os.ReadFile(h.layout.PendingUpgradePath())
			early, err := countEarly(h, tc.running, &lockRecorder{})
			if err != nil || early.Counted || early.Guard != nil {
				t.Fatalf("early = %+v, %v", early, err)
			}
			if after, _ := os.ReadFile(h.layout.PendingUpgradePath()); string(after) != string(before) {
				t.Fatalf("the marker changed:\n%s\n->\n%s", before, after)
			}
		})
	}
	t.Run("no marker", func(t *testing.T) {
		h := newHarness(t, t.TempDir())
		h.writeExistingInstall("v1.0.0")
		l := &lockRecorder{}
		if early, err := countEarly(h, "v1.0.0", l); err != nil || early.Counted || len(l.dirs) != 0 {
			t.Fatalf("early = %+v, %v, lock taken %v", early, err, l.dirs)
		}
	})
	t.Run("the lock cannot be taken", func(t *testing.T) {
		h, _ := stageForGuard(t)
		if early, err := countEarly(h, "v2.0.0", &lockRecorder{err: errors.New("held by reset-password")}); err == nil || early.Counted {
			t.Fatalf("early = %+v, %v", early, err)
		}
		if p := pendingOf(t, h.layout); p == nil || p.Starts != 0 {
			t.Fatalf("pending = %+v, want it uncounted", p)
		}
	})
}

// A failed preflight's detail keeps the start of what it printed (a flag
// error before the usage, a panic before its stack) and the end (the error
// serve returned), and says when it dropped the middle.
func TestPreflightDetailKeepsTheStartAndTheEnd(t *testing.T) {
	short := &headTailBuffer{limit: 8}
	_, _ = short.Write([]byte("abc"))
	_, _ = short.Write([]byte("defghij"))
	if got := short.String(); got != "abcdefghij" {
		t.Fatalf("short = %q", got)
	}
	long := &headTailBuffer{limit: 8}
	for _, p := range []string{"cause: x", " usage usage usage ", "the end"} {
		if n, err := long.Write([]byte(p)); n != len(p) || err != nil {
			t.Fatalf("write = %d, %v", n, err)
		}
	}
	if got := long.String(); got != "cause: x\n...\n the end" {
		t.Fatalf("long = %q", got)
	}
}
