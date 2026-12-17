//go:build unix

package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/testenv/testport"
	"gpuworks.ai/gpuworks/internal/version"
)

// panicBeforeMainEnv makes the test binary, started as the server
// (serveStopTestChild), panic before Main runs: a release whose package
// initialisation panics.
const panicBeforeMainEnv = "GPUWORKS_TEST_PANIC_BEFORE_MAIN"

// testReleaseEnv is the release the test binary, started as the server,
// reports itself as (version.Version): a test build has none, and an
// upgrade refuses a build without one.
const testReleaseEnv = "GPUWORKS_TEST_RELEASE"

// newRelease is the release the console upgrade installs.
const newRelease = "v2.0.0"

const oldServerScript = "#!/bin/sh\necho 'gpuworks v1.0.0 (old, 2026-01-01)'\n"

// upgradeTree is an installation as `gpuworks install` lays it out, running
// v1.0.0, with this package's code as the server staging a console upgrade
// (the old release) and the test binary as the release it installs (the new
// one), started by a script that answers like a release.
type upgradeTree struct {
	layout selfinstall.Layout
	// ran is where the release's script notes each serve it was started for.
	ran string
}

func newUpgradeTree(t *testing.T, config string) upgradeTree {
	t.Helper()
	dir := t.TempDir()
	layout := selfinstall.NewLayout(dir, filepath.Join(dir, "data"), "")
	if err := os.MkdirAll(layout.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if config == "" {
		config = fmt.Sprintf("listen:\n  console: [%q]\ndata_dir: %s\n", testport.Address(t), layout.DataDir)
	}
	for _, f := range []struct {
		path, content string
		mode          os.FileMode
	}{
		{layout.Binary(), oldServerScript, 0o755},
		{filepath.Join(layout.DataDir, "master.key"), "key", 0o600},
		{filepath.Join(layout.DataDir, "gpuworks.db"), "live database", 0o600},
		{layout.ConfigPath(), config, 0o600},
	} {
		if err := os.WriteFile(f.path, []byte(f.content), f.mode); err != nil {
			t.Fatal(err)
		}
	}
	return upgradeTree{layout: layout, ran: filepath.Join(dir, "serve-ran")}
}

// releaseArchive is a release whose `serve` is this test binary's real serve.
// protocol is what it answers for the console upgrade protocol; env is set
// for its serve.
func (u upgradeTree) releaseArchive(t *testing.T, protocol int, env string) *bytes.Reader {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"  version) echo 'gpuworks " + newRelease + " (c0ffee, 2026-12-09)' ;;\n" +
		fmt.Sprintf("  %s) echo %d ;;\n", selfinstall.ConsoleUpgradeProtocolCommand, protocol) +
		"  serve) echo \"$" + selfinstall.StartPreflightEnv + "\" >> '" + u.ran + "'; " +
		serveStopChildEnv + "=1 " + testReleaseEnv + "=" + newRelease + " " + env + " exec '" + exe + "' \"$@\" ;;\n" +
		"  *) exit 2 ;;\nesac\n"
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	name := fmt.Sprintf("gpuworks-%s-%s-%s/gpuworks", newRelease, runtime.GOOS, runtime.GOARCH)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(script))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(script)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf.Bytes())
}

// stage is the running v1.0.0 server staging archive as the console does,
// with the server's arguments and holding the server lock, as a running
// server does.
func (u upgradeTree) stage(t *testing.T, archive io.Reader, serveArgs []string) (selfinstall.InServiceUpgrade, error) {
	t.Helper()
	release, err := takeServerLock(u.layout.DataDir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	deps := selfinstall.NewDeps(io.Discard)
	deps.ServeArgs = serveArgs
	installer := selfinstall.New(u.layout, deps, &selfinstall.IO{Out: io.Discard, Err: io.Discard, Quiet: true})
	snapshot := func(dest string) error { return os.WriteFile(dest, []byte("live database"), 0o600) }
	return installer.StageInService(context.Background(), "v1.0.0", archive, snapshot, "admin")
}

// serves lists the serves the release was started for: "1" for a preflight,
// "" for a real start.
func (u upgradeTree) serves(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(u.ran)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (u upgradeTree) assertUnchanged(t *testing.T) {
	t.Helper()
	if got, _ := os.ReadFile(u.layout.Binary()); string(got) != oldServerScript {
		t.Fatalf("the installed binary changed:\n%s", got)
	}
	if _, err := os.Stat(u.layout.PendingUpgradePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused upgrade left a marker: %v", err)
	}
	if backups, _ := filepath.Glob(filepath.Join(u.layout.BackupsDir, "*")); len(backups) != 0 {
		t.Fatalf("a refused upgrade left a backup: %v", backups)
	}
}

// The old release (this package's console upgrade, with the start
// preflight) against a new release that fails before its start guard - its
// flags, its configuration, a panic while it initialises - with the real
// serve: the upgrade is refused with what the release printed, and nothing
// is changed, so the running server goes on serving. A release that gets to
// its guard passes, while the running server holds the server lock.
//
//	go test ./internal/server/cli -run '^TestConsoleUpgradeStartPreflightMatrix$' -count=1 -v
func TestConsoleUpgradeStartPreflightMatrix(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string // server.yaml; "" for a valid one
		flags  []string
		env    string
		detail string // in the refusal; "" when the upgrade passes
	}{
		{name: "a flag the release does not know", flags: []string{"--retired-flag"}, detail: "flag provided but not defined: -retired-flag"},
		{name: "a configuration the release refuses", config: "listen:\n  console: [\"127.0.0.1:1\"]\nretired_key: 1\n", detail: "retired_key"},
		{name: "a panic while the release initialises", env: panicBeforeMainEnv + "=1", detail: "panic: a package of this release panics while it initialises"},
		{name: "a release that gets to its guard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newUpgradeTree(t, tc.config)
			args := append([]string{"serve", "--config", u.layout.ConfigPath()}, tc.flags...)
			up, err := u.stage(t, u.releaseArchive(t, 3, tc.env), args)
			if got := u.serves(t); len(got) != 1 || got[0] != "1" {
				t.Fatalf("the release was started %q, want once as a preflight", got)
			}
			if tc.detail != "" {
				var refused *selfinstall.StartPreflightError
				if !errors.As(err, &refused) || refused.Release != newRelease || !strings.Contains(refused.Detail, tc.detail) {
					t.Fatalf("err = %v, want a StartPreflightError naming %q", err, tc.detail)
				}
				u.assertUnchanged(t)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if up.To != newRelease {
				t.Fatalf("staged %+v", up)
			}
			// The preflight neither counted a start nor wrote beside the
			// running server: no log file, no lock taken (it is held).
			if logs, _ := filepath.Glob(filepath.Join(u.layout.DataDir, "logs", "*")); len(logs) != 0 {
				t.Fatalf("the preflight wrote logs: %v", logs)
			}
		})
	}
}

// A release from before the preflight (protocol 2) is not started before the
// upgrade: started, it would serve for real. It is staged as before.
func TestConsoleUpgradeSkipsThePreflightOfAReleaseBeforeIt(t *testing.T) {
	u := newUpgradeTree(t, "")
	args := []string{"serve", "--config", u.layout.ConfigPath(), "--retired-flag"}
	up, err := u.stage(t, u.releaseArchive(t, 2, ""), args)
	if err != nil || up.To != newRelease {
		t.Fatalf("staged %+v, %v", up, err)
	}
	if got := u.serves(t); len(got) != 0 {
		t.Fatalf("a release from before the preflight was started %q", got)
	}
	if got, _ := os.ReadFile(u.layout.Binary()); string(got) == oldServerScript {
		t.Fatal("the release was not installed")
	}
}

// The early start count alone: the preflight passed (what fails depends on
// the service manager's environment, or the unit changed after it), and the
// installed release fails before its start guard at every start. Each start
// is counted before its flags are parsed, and the start after the last one
// restores the previous release and its database.
func TestConsoleUpgradeRollsBackAReleaseThatFailsBeforeItsGuard(t *testing.T) {
	u := newUpgradeTree(t, "")
	if _, err := u.stage(t, u.releaseArchive(t, 3, ""), []string{"serve", "--config", u.layout.ConfigPath()}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(u.layout.DataDir, "gpuworks.db"), []byte("database the new release migrated"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := func() string {
		cmd := exec.Command(u.layout.Binary(), "serve", "--config", u.layout.ConfigPath(), "--retired-flag")
		cmd.Env = append(os.Environ(), "GPUWORKS_ADMIN_PASSWORD=gpuworks-test-password-2026")
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("a start with a flag the release does not know succeeded:\n%s", out)
		}
		return string(out)
	}
	const starts = 3 // maxUpgradeStarts in selfinstall
	for n := 1; n <= starts; n++ {
		if out := start(); !strings.Contains(out, "flag provided but not defined") {
			t.Fatalf("start %d:\n%s", n, out)
		}
		if got, _ := os.ReadFile(u.layout.Binary()); string(got) == oldServerScript {
			t.Fatalf("rolled back after %d starts, want %d", n, starts)
		}
	}
	if out := start(); !strings.Contains(out, "rolled back to v1.0.0") {
		t.Fatalf("the start after the last:\n%s", out)
	}
	if got, _ := os.ReadFile(u.layout.Binary()); string(got) != oldServerScript {
		t.Fatalf("binary after the rollback:\n%s", got)
	}
	if got, _ := os.ReadFile(filepath.Join(u.layout.DataDir, "gpuworks.db")); string(got) != "live database" {
		t.Fatalf("database after the rollback = %q", got)
	}
	if _, err := os.Stat(u.layout.PendingUpgradePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the marker survived the rollback: %v", err)
	}
	entries, err := selfinstall.ReadHistory(u.layout.HistoryPath())
	if err != nil || len(entries) != 1 || !entries[0].ConfirmedRollback() {
		t.Fatalf("history = %+v, %v", entries, err)
	}
}

// Without systemd the supervisor is the new release too once something
// starts it again (a container restarted after the swap). It starts serve
// without the flag and each of those starts is counted, so the supervisor's
// own start is not: counted, it would use one of the new release's starts up
// and roll back one start early.
func TestConsoleUpgradeDoesNotCountTheSupervisorsStart(t *testing.T) {
	u := newUpgradeTree(t, "")
	if _, err := u.stage(t, u.releaseArchive(t, 3, ""), []string{"serve", "--supervise", "--config", u.layout.ConfigPath()}); err != nil {
		t.Fatal(err)
	}
	running := version.Version
	version.Version = newRelease
	t.Cleanup(func() { version.Version = running })
	starts := func() int {
		t.Helper()
		data, err := os.ReadFile(u.layout.PendingUpgradePath())
		if err != nil {
			t.Fatal(err)
		}
		var marker struct {
			Starts int `json:"starts"`
		}
		if err := json.Unmarshal(data, &marker); err != nil {
			t.Fatal(err)
		}
		return marker.Starts
	}
	counted, err := countConsoleUpgradeStart(discardLog(), []string{"--supervise", "--config", u.layout.ConfigPath()})
	if err != nil || counted || starts() != 0 {
		t.Fatalf("the supervisor's start: counted %v, %v, starts %d; want not counted", counted, err, starts())
	}
	counted, err = countConsoleUpgradeStart(discardLog(), selfinstall.WithoutSuperviseFlag([]string{"--supervise", "--config", u.layout.ConfigPath()}))
	if err != nil || !counted || starts() != 1 {
		t.Fatalf("the server it starts: counted %v, %v, starts %d; want counted once", counted, err, starts())
	}
}
