package selfinstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
)

//	CGO_ENABLED=0 go test -run 'TestUpgradeAsksTheReleaseGuard' ./internal/server/selfinstall/

// An upgrade that would switch the binary asks the release guard with the
// data directory, the target and the build time the site reports for it,
// before it changes anything, a --force downgrade and --check included: a
// refusal is the upgrade's answer and leaves the binary, the service and
// the backups as they were. An installation already at the target
// switches nothing and never asks; a guard that allows lets the upgrade
// run.
func TestUpgradeAsksTheReleaseGuard(t *testing.T) {
	refused := errors.New("injected release guard refusal")
	for mode, c := range map[string]struct{ local, target string }{
		"upgrade": {"v1.0.0", "v2.0.0"},
		"force":   {"v2.0.0", "v1.0.0"},
		"check":   {"v1.0.0", "v2.0.0"},
	} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t, t.TempDir())
			h.writeExistingInstall(c.local)
			h.useSite(c.target, []byte("other release"))
			var asked []string
			h.installer.WithReleaseGuard(func(_ context.Context, dataDir, release, builtAt string) error {
				asked = append(asked, dataDir+" "+release+" "+builtAt)
				return refused
			})
			req := h.upgradeReq()
			req.Force = mode == "force"
			req.Check = mode == "check"
			if _, err := h.installer.Upgrade(context.Background(), req); !errors.Is(err, refused) {
				t.Fatalf("upgrade = %v, want the guard's refusal", err)
			}
			if fmt.Sprint(asked) != "["+h.layout.DataDir+" "+c.target+" 2026-01-01T00:00:00Z]" {
				t.Fatalf("the guard was asked %v", asked)
			}
			if got := readFile(t, h.layout.Binary()); got != "old binary" {
				t.Fatalf("a refused upgrade replaced the binary: %q", got)
			}
			if h.run.ran("sudo systemctl stop gpuworks") {
				t.Fatalf("a refused upgrade stopped the service: %v", h.run.executed())
			}
			if _, err := os.Stat(h.layout.BackupsDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a refused upgrade was backed up: %v", err)
			}
		})
	}

	current := newHarness(t, t.TempDir())
	current.writeExistingInstall("v2.0.0")
	current.useSite("v2.0.0", []byte("new binary"))
	current.installer.WithReleaseGuard(func(context.Context, string, string, string) error {
		t.Fatal("an installation at the target asked the guard")
		return nil
	})
	if report, err := current.installer.Upgrade(context.Background(), current.upgradeReq()); err != nil || !report.UpToDate {
		t.Fatalf("an installation at the target = %+v, %v", report, err)
	}

	allowed := newHarness(t, t.TempDir())
	allowed.writeExistingInstall("v1.0.0")
	allowed.useSite("v2.0.0", []byte("new binary"))
	allowed.installer.WithReleaseGuard(func(context.Context, string, string, string) error { return nil })
	if _, err := allowed.installer.Upgrade(context.Background(), allowed.upgradeReq()); err != nil {
		t.Fatalf("an allowed upgrade: %v", err)
	}
	if got := readFile(t, allowed.layout.Binary()); got != "new binary" {
		t.Fatalf("binary after an allowed upgrade = %q", got)
	}
}
