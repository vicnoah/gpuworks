//go:build multiproc

package l2

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// An installation made before server.yaml (by a release before v26.11.0)
// kept its settings in install.json and passed them to the server on its
// command line or in its unit's environment. This release no longer converts
// that layout: every command that acts on the installation, and serve started
// the way such a unit starts it, refuses with a message that names the
// directory and the release to upgrade with first, and leaves every byte of
// the installation as it was.
func TestCommandsRefuseAnInstallJSONInstallation(t *testing.T) {
	site := newReleaseSite(t)
	site.publish(t, "v1.2.4", buildServerRelease(t, "v1.2.4"))
	fx := installControlPlane(t, "v1.2.3")
	addr := strings.TrimPrefix(fx.base, "http://")
	logFile := filepath.Join(fx.dir, "logs", "gpuworks-server.log")

	// Put the installation back into the layout the older release's install
	// and upgrade left: install.json instead of server.yaml.
	stopInstalledControlPlane(t, fx.dir)
	if err := os.Remove(filepath.Join(fx.dir, "server.yaml")); err != nil {
		t.Fatal(err)
	}
	installJSON := filepath.Join(fx.dir, "install.json")
	if err := os.WriteFile(installJSON, fmt.Appendf(nil, `{
  "version": 1,
  "release_id": "v1.2.3",
  "dir": %q,
  "data_dir": %q,
  "logs_dir": %q,
  "addr": %q,
  "service_user": "",
  "mode": "nohup",
  "trusted_proxies": "127.0.0.1/32,::1/128",
  "log_max_size": "10MB",
  "log_keep": 20,
  "installed_at": "2026-09-10T14:45:40Z"
}
`, fx.dir, fx.dataDir, filepath.Dir(logFile), addr), 0o644); err != nil {
		t.Fatal(err)
	}
	before := installTree(t, fx.dir)
	if before[installJSON] == "" || before[filepath.Join(fx.dataDir, "gpuworks.db")] == "" {
		t.Fatalf("fixture tree = %v", slices.Sorted(maps.Keys(before)))
	}

	for _, args := range [][]string{
		{"upgrade", "--dir", fx.dir, "--base-url", site.URL},
		{"upgrade", "--dir", fx.dir, "--base-url", site.URL, "--check"},
		{"install", "--dir", fx.dir, "--addr", addr, "--no-systemd", "--service-user", "root", "--quiet", "--password", controlPlanePassword},
		{"restart", "--dir", fx.dir},
		{"stop", "--dir", fx.dir},
		{"uninstall", "--dir", fx.dir, "--yes"},
		{"uninstall", "--dir", fx.dir, "--yes", "--purge"},
	} {
		out, err := runToolErr(t, fx.bin, args...)
		if err == nil {
			t.Fatalf("%s succeeded:\n%s", strings.Join(args, " "), out)
		}
		assertPreServerYAMLRefusal(t, strings.Join(args, " "), out, fx.dir)
		assertTreeUnchanged(t, strings.Join(args, " "), before, installTree(t, fx.dir))
	}

	// serve as such a unit starts it: no --config, the settings in the
	// environment, the installation directory as the working directory.
	ctx, cancel := context.WithTimeout(context.Background(), toolTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, fx.bin, "serve", "--log-file", logFile)
	cmd.Dir = fx.dir
	cmd.Env = append(os.Environ(), "GPUWORKS_ADDR="+addr, "GPUWORKS_DATA_DIR="+fx.dataDir,
		"GPUWORKS_TRUSTED_PROXIES=127.0.0.1/32,::1/128")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("serve succeeded:\n%s", out)
	}
	if !strings.Contains(string(out), "INSTALLATION_PREDATES_SERVER_YAML") {
		t.Fatalf("serve output:\n%s", out)
	}
	assertTreeUnchanged(t, "serve", before, installTree(t, fx.dir))
}

func assertPreServerYAMLRefusal(t *testing.T, command, out, dir string) {
	t.Helper()
	for _, want := range []string{dir + " was installed by a release before v26.11.0", "v26.11 or v26.12",
		"`gpuworks install --dir " + dir + "`", "nothing was changed"} {
		if !strings.Contains(out, want) {
			t.Fatalf("%s output lacks %q:\n%s", command, want, out)
		}
	}
}

// installTree is every path under dir with its mode, and its content or
// symlink target.
func installTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		value := info.Mode().String()
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			value += " -> " + target
		case !d.IsDir():
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			value += " " + string(raw)
		}
		tree[path] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func assertTreeUnchanged(t *testing.T, command string, before, after map[string]string) {
	t.Helper()
	if maps.Equal(before, after) {
		return
	}
	paths := map[string]bool{}
	for path := range before {
		paths[path] = true
	}
	for path := range after {
		paths[path] = true
	}
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		if b, a := before[path], after[path]; b != a {
			t.Errorf("%s: %s changed (before %d bytes, after %d bytes)", command, path, len(b), len(a))
		}
	}
	t.Fatalf("%s changed the installation", command)
}
