package selfinstall

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// legacyInstall is what writeInstallJSONInstall laid down.
type legacyInstall struct {
	DataDir string
	LogsDir string
}

// writeInstallJSONInstall lays down an installation made before server.yaml,
// as its install and upgrade left it: install.json, a systemd unit passing the
// settings as environment variables, the binary, a database and a log. The
// data and log directories are outside the install directory, as install.json
// allowed.
func (h *harness) writeInstallJSONInstall(releaseID, addr string) legacyInstall {
	h.t.Helper()
	root := mustEvalSymlinks(h.t, h.t.TempDir())
	old := legacyInstall{DataDir: filepath.Join(root, "srv-data"), LogsDir: filepath.Join(root, "srv-logs")}
	writeFile(h.t, h.layout.Binary(), "old binary", 0o755)
	writeFile(h.t, filepath.Join(old.DataDir, "gpuworks.db"), "old database", 0o600)
	writeFile(h.t, filepath.Join(old.DataDir, "master.key"), "old key", 0o600)
	writeFile(h.t, filepath.Join(old.LogsDir, "gpuworks-server.log"), "old log\n", 0o640)
	writeFile(h.t, h.layout.installJSONPath(), fmt.Sprintf(`{
  "version": 1,
  "release_id": %q,
  "dir": %q,
  "data_dir": %q,
  "logs_dir": %q,
  "addr": %q,
  "service_user": "gpuworks",
  "unit": "/etc/systemd/system/gpuworks.service",
  "mode": "systemd",
  "trusted_proxies": "127.0.0.1/32,::1/128",
  "log_max_size": "5MB",
  "log_keep": 7,
  "installed_at": "2026-09-10T14:45:40Z",
  "updated_at": "2026-09-28T23:04:01Z"
}
`, releaseID, h.layout.Dir, old.DataDir, old.LogsDir, addr), 0o644)
	writeFile(h.t, h.layout.UnitPath(), fmt.Sprintf(`[Unit]
Description=gpuworks control plane
Documentation=https://gpuworks.zstack.ai/
After=network-online.target
RequiresMountsFor=%[2]s

[Service]
Type=simple
User=gpuworks
Environment=GPUWORKS_ADDR=%[4]s
Environment=GPUWORKS_DATA_DIR=%[2]s
Environment=GPUWORKS_TRUSTED_PROXIES=127.0.0.1/32,::1/128
ExecStart=%[1]s serve --log-file %[3]s/gpuworks-server.log --log-max-size 5MB --log-keep 7
ExecStartPre=/usr/bin/test -x %[1]s
Restart=always
RestartSec=3
TimeoutStopSec=30

[Install]
WantedBy=multi-user.target
`, h.layout.Binary(), old.DataDir, old.LogsDir, addr), 0o644)
	h.reportsRelease(releaseID)
	// The operator runs the installed binary, as `./gpuworks upgrade` in the
	// install directory does. useSite builds a new installer, so it comes first.
	h.installer.WithSelf(h.layout.Binary())
	return old
}

// legacyTree records every path, mode, content and symlink target an
// installation made before server.yaml owns, so a refusal can be shown to
// have changed nothing.
func (h *harness) legacyTree(old legacyInstall) map[string]string {
	h.t.Helper()
	return uninstallSnapshot(h.t, h.layout.Dir, old.DataDir, old.LogsDir, h.layout.UnitDir, h.layout.LaunchdDir)
}

// assertRefusedUnchanged checks that err is the coded refusal naming the
// directory and install.json, and that nothing was written, removed or run.
func (h *harness) assertRefusedUnchanged(err error, before map[string]string, old legacyInstall) {
	h.t.Helper()
	var product *messages.ProductError
	if !errors.As(err, &product) || product.Code() != messages.ErrorInstallationPredatesServerYAML {
		h.t.Fatalf("err = %v; want %s", err, messages.ErrorInstallationPredatesServerYAML)
	}
	if params := product.Params(); params["dir"] != h.layout.Dir || params["found"] != h.layout.installJSONPath() ||
		params["fix"] != "gpuworks install --dir "+h.layout.Dir {
		h.t.Fatalf("params = %v", params)
	}
	if !strings.Contains(err.Error(), "v26.11 or v26.12") || !strings.Contains(err.Error(), h.layout.installJSONPath()) ||
		!strings.Contains(err.Error(), "`gpuworks install --dir "+h.layout.Dir+"`") {
		h.t.Fatalf("fallback = %q", err.Error())
	}
	if errors.Is(err, ErrNotInstalled) {
		h.t.Fatalf("the refusal reads as no installation: %v", err)
	}
	after := h.legacyTree(old)
	if !maps.Equal(before, after) {
		paths := map[string]bool{}
		for path := range before {
			paths[path] = true
		}
		for path := range after {
			paths[path] = true
		}
		for _, path := range slices.Sorted(maps.Keys(paths)) {
			if before[path] != after[path] {
				h.t.Errorf("%s: before %q, after %q", path, before[path], after[path])
			}
		}
		h.t.Fatal("the refused command changed the installation")
	}
	if ran := h.run.executed(); len(ran) != 0 {
		h.t.Fatalf("the refused command ran %v", ran)
	}
	if len(h.starts) != 0 {
		h.t.Fatalf("the refused command started %v", h.starts)
	}
}

// Every command that acts on an installation refuses one made before
// server.yaml with the same code, before it converts, writes, removes or runs
// anything: the directory, the data and log directories and the unit are
// byte-for-byte what they were.
func TestCommandsRefuseAnInstallationMadeBeforeServerYAML(t *testing.T) {
	for _, tc := range []struct {
		name  string
		nohup bool
		run   func(h *harness) error
	}{
		{name: "install", run: func(h *harness) error {
			h.installSelf("binary v2")
			_, err := h.installer.Install(context.Background(), h.quiet())
			return err
		}},
		{name: "install without an address", run: func(h *harness) error {
			h.installSelf("binary v2")
			req := h.quiet()
			req.Addr, req.AddrSet = "", false
			_, err := h.installer.Install(context.Background(), req)
			return err
		}},
		{name: "upgrade", run: func(h *harness) error {
			_, err := h.installer.Upgrade(context.Background(), h.upgradeReq())
			return err
		}},
		{name: "upgrade check", run: func(h *harness) error {
			req := h.upgradeReq()
			req.Check = true
			_, err := h.installer.Upgrade(context.Background(), req)
			return err
		}},
		{name: "upgrade from another binary", run: func(h *harness) error {
			h.installSelf("another binary")
			_, err := h.installer.Upgrade(context.Background(), h.upgradeReq())
			return err
		}},
		{name: "upgrade nohup", nohup: true, run: func(h *harness) error {
			_, err := h.installer.Upgrade(context.Background(), h.upgradeReq())
			return err
		}},
		{name: "restart", run: func(h *harness) error {
			_, err := h.installer.Restart(context.Background())
			return err
		}},
		{name: "restart nohup", nohup: true, run: func(h *harness) error {
			_, err := h.installer.Restart(context.Background())
			return err
		}},
		{name: "stop", run: func(h *harness) error {
			_, err := h.installer.Stop(context.Background())
			return err
		}},
		{name: "staged steps check", run: func(h *harness) error {
			_, err := h.installer.CheckServiceStoppedSteps(context.Background())
			return err
		}},
		{name: "uninstall", run: func(h *harness) error {
			_, err := h.installer.Uninstall(context.Background(), UninstallRequest{Resources: emptyUninstallResources, Yes: true}, nil)
			return err
		}},
		{name: "uninstall purge", run: func(h *harness) error {
			_, err := h.installer.Uninstall(context.Background(), UninstallRequest{Resources: emptyUninstallResources, Yes: true, Purge: true}, nil)
			return err
		}},
		{name: "uninstall dry run", run: func(h *harness) error {
			_, err := h.installer.Uninstall(context.Background(), UninstallRequest{Resources: emptyUninstallResources, DryRun: true, Purge: true}, nil)
			return err
		}},
		{name: "uninstall nohup", nohup: true, run: func(h *harness) error {
			_, err := h.installer.Uninstall(context.Background(), UninstallRequest{Resources: emptyUninstallResources, Yes: true, Purge: true}, nil)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, filepath.Join(t.TempDir(), "server"))
			h.useSite("v2.0.0", []byte("new binary"))
			old := h.writeInstallJSONInstall("v1.0.0", h.freeAddr())
			if tc.nohup {
				h.supervisedByNohup()
			}
			before := h.legacyTree(old)
			if before[h.layout.installJSONPath()] == "" || before[filepath.Join(old.DataDir, "gpuworks.db")] == "" {
				t.Fatalf("fixture tree = %v", slices.Sorted(maps.Keys(before)))
			}

			err := tc.run(h)
			h.assertRefusedUnchanged(err, before, old)
		})
	}
}

func TestReadInstallationRefusesAnInstallationMadeBeforeServerYAML(t *testing.T) {
	h := newHarness(t, t.TempDir())
	old := h.writeInstallJSONInstall("v1.0.0", ":8800")
	before := h.legacyTree(old)
	_, err := h.installer.readInstallation(context.Background())
	h.assertRefusedUnchanged(err, before, old)

	// A damaged install.json is refused the same way: it is not read.
	writeFile(t, h.layout.installJSONPath(), `{"addr": `, 0o644)
	before = h.legacyTree(old)
	_, err = h.installer.readInstallation(context.Background())
	h.assertRefusedUnchanged(err, before, old)
}

// An install.json that cannot be looked at is neither "no installation" nor
// the refusal: every command stops with the error and the path, before it
// writes, removes or runs anything. A symlink loop gives a Stat error other
// than fs.ErrNotExist even when the tests run as root.
func TestAnInstallJSONThatCannotBeLookedAtStopsTheCommand(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(h *harness) error
	}{
		{name: "install", run: func(h *harness) error {
			h.installSelf("binary v2")
			_, err := h.installer.Install(context.Background(), h.quiet())
			return err
		}},
		{name: "upgrade", run: func(h *harness) error {
			_, err := h.installer.Upgrade(context.Background(), h.upgradeReq())
			return err
		}},
		{name: "uninstall purge", run: func(h *harness) error {
			_, err := h.installer.Uninstall(context.Background(), UninstallRequest{Resources: emptyUninstallResources, Yes: true, Purge: true}, nil)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, filepath.Join(t.TempDir(), "server"))
			h.useSite("v2.0.0", []byte("new binary"))
			old := h.writeInstallJSONInstall("v1.0.0", h.freeAddr())
			path := h.layout.installJSONPath()
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(installJSONFile, path); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); err == nil || errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("fixture: stat install.json = %v; want an error other than not-exist", err)
			}
			before := h.legacyTree(old)

			err := tc.run(h)
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "nothing was changed") {
				t.Fatalf("err = %v; want the stat error naming %s", err, path)
			}
			if errors.Is(err, ErrNotInstalled) || errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("an unreadable install.json reads as no installation: %v", err)
			}
			var product *messages.ProductError
			if errors.As(err, &product) {
				t.Fatalf("an install.json that was never seen got code %s", product.Code())
			}
			if after := h.legacyTree(old); !maps.Equal(before, after) {
				t.Fatalf("the stopped command changed the installation:\nbefore %v\nafter  %v", before, after)
			}
			if ran := h.run.executed(); len(ran) != 0 {
				t.Fatalf("the stopped command ran %v", ran)
			}
			if len(h.starts) != 0 {
				t.Fatalf("the stopped command started %v", h.starts)
			}
		})
	}
}

// An install.json left beside server.yaml is the installation's own leftover:
// server.yaml is read and nothing is refused.
func TestServerYAMLWinsOverALeftoverInstallJSON(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.writeExistingInstall("v1.0.0")
	writeFile(t, h.layout.installJSONPath(), `{"version":1,"data_dir":"/srv/elsewhere"}`, 0o644)

	inst, err := h.installer.readInstallation(context.Background())
	if err != nil || inst.Config.DataDir == "/srv/elsewhere" {
		t.Fatalf("installation = %+v, %v", inst, err)
	}
	if err := h.layout.refusePreServerYAML(); err != nil {
		t.Fatalf("refused beside server.yaml: %v", err)
	}
}

// A directory with neither file is no installation, not a refusal.
func TestAnEmptyDirectoryIsNotInstalledRatherThanRefused(t *testing.T) {
	h := newHarness(t, t.TempDir())
	_, err := h.installer.readInstallation(context.Background())
	if !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("err = %v", err)
	}
	var product *messages.ProductError
	if errors.As(err, &product) {
		t.Fatalf("an empty directory got code %s", product.Code())
	}
}
