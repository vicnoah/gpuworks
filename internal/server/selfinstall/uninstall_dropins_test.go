package selfinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/selfinstall/selfinstalltest"
)

const (
	coreDropIn    = "host-identity"
	licenseDropIn = "license-host-identity"
)

// dropInFixture is uninstallFixture on a modelled systemd host
// (selfinstalltest.Host), whose manager has loaded and started the unit,
// with two hooks that write the product's drop-ins through WriteDropIn
// when the test installs them: one with the core's name, one with the
// enterprise license's. The files are really on disk, so the override
// check sees them.
type dropInFixture struct {
	*harness
	host  *selfinstalltest.Host
	hooks []*fakeHook
	log   *hookLog
}

func newDropInFixture(t *testing.T) *dropInFixture {
	t.Helper()
	h := uninstallFixture(t)
	f := &dropInFixture{harness: h, log: &hookLog{}}
	f.host = selfinstalltest.NewHost(h.layout.UnitDir, ServiceName, h.layout.Dir)
	h.run.host = f.host
	f.hooks = []*fakeHook{
		{name: coreDropIn, log: f.log, dropIn: productDropInContents["core current"]},
		{name: licenseDropIn, log: f.log, dropIn: productDropInContents["license current"]},
	}
	hooks := make([]InstallHook, len(f.hooks))
	for n, hook := range f.hooks {
		hooks[n] = hook
	}
	h.installer.WithHooks(hooks...)
	return f
}

// install runs the hooks' Install as install does under systemd, which
// writes their drop-ins.
func (f *dropInFixture) install() {
	f.t.Helper()
	if err := f.installer.runInstallHooks(context.Background(), ModeSystemd, DefaultServiceUser); err != nil {
		f.t.Fatal(err)
	}
	for _, name := range []string{coreDropIn, licenseDropIn} {
		if _, err := os.Stat(f.layout.DropInPath(name)); err != nil {
			f.t.Fatalf("the hook did not write %s: %v", name, err)
		}
	}
	// What the uninstall runs is what the test then reads.
	f.log.mu.Lock()
	f.log.calls = nil
	f.log.mu.Unlock()
	f.run.mu.Lock()
	f.run.calls = nil
	f.run.mu.Unlock()
}

func (f *dropInFixture) dropInDir() string { return filepath.Dir(f.layout.DropInPath(coreDropIn)) }

func (f *dropInFixture) uninstall(req UninstallRequest) (UninstallReport, error) {
	req.Resources = emptyUninstallResources
	return f.installer.Uninstall(context.Background(), req, nil)
}

// loadState is what the modelled manager answers for the unit.
func (f *dropInFixture) loadState() string {
	f.t.Helper()
	out, _, err := f.host.Exec("systemctl", []string{"show", "-p", "LoadState", ServiceName}, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

// The product's drop-ins go with the unit: each after the unit is removed
// and systemd reloaded, before the hooks run, and the directory after the
// hooks; each is in the plan and in the report.
func TestUninstallRemovesTheProductsDropIns(t *testing.T) {
	f := newDropInFixture(t)
	f.install()
	report, err := f.uninstall(UninstallRequest{Yes: true})
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, f.out.String())
	}
	core, license := f.layout.DropInPath(coreDropIn), f.layout.DropInPath(licenseDropIn)
	assertUninstallAbsent(t, f.layout.UnitPath(), core, license, f.dropInDir(), f.layout.Binary())
	for _, path := range []string{f.layout.UnitPath(), core, license, f.dropInDir()} {
		if !slices.Contains(report.Removed, path) {
			t.Errorf("removed = %q, want %s", report.Removed, path)
		}
	}
	for _, path := range []string{core, license} {
		if !strings.Contains(f.out.String(), "remove: "+path+"\n") {
			t.Errorf("the plan does not list %s:\n%s", path, f.out.String())
		}
	}
	if !f.run.ranInOrder("sudo systemctl stop gpuworks", "sudo systemctl disable gpuworks", "sudo rm -f "+f.layout.UnitPath(),
		"sudo systemctl daemon-reload", "sudo rm -f "+core, "sudo rm -f "+license,
		"sudo hook-"+licenseDropIn+" uninstall", "sudo hook-"+coreDropIn+" uninstall", "sudo rmdir "+f.dropInDir()) {
		t.Fatalf("uninstall order:\n%s", strings.Join(f.run.executed(), "\n"))
	}
	if got := f.loadState(); got != "LoadState=not-found" {
		t.Fatalf("after uninstall systemd answers %s", got)
	}
}

// A product drop-in an operator edited within the allowlist is removed and
// listed in the plan, as the next upgrade would overwrite it.
func TestUninstallRemovesAnEditedProductDropIn(t *testing.T) {
	f := newDropInFixture(t)
	f.install()
	core := f.layout.DropInPath(coreDropIn)
	writeFile(t, core, readFile(t, core)+"Environment=FOO=1\n", 0o644)
	before := uninstallSnapshot(t, f.layout.Dir, f.layout.UnitDir)
	report, err := f.uninstall(UninstallRequest{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if after := uninstallSnapshot(t, f.layout.Dir, f.layout.UnitDir); !reflect.DeepEqual(before, after) {
		t.Fatal("a dry run changed files")
	}
	if len(f.log.list()) != 0 {
		t.Fatalf("a dry run ran hooks: %q", f.log.list())
	}
	if !slices.Contains(report.Removed, core) || !strings.Contains(f.out.String(), "remove: "+core+"\n") {
		t.Fatalf("the dry run does not list the edited drop-in: %q\n%s", report.Removed, f.out.String())
	}
	if _, err := f.uninstall(UninstallRequest{Yes: true}); err != nil {
		t.Fatal(err)
	}
	assertUninstallAbsent(t, core, f.dropInDir(), f.layout.UnitPath())
}

// Anything uninstall does not recognise as the product's refuses it before
// anything changes, each file listed: an operator's override even when it
// changes nothing about ownership, kill-mode.conf (a member's, never the
// single server's), a product name outside the allowlist, a product name
// in another search path or prefix directory, and a link.
func TestUninstallRefusesWhatIsNotTheProducts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *dropInFixture) []string
	}{
		{"operator overrides", func(f *dropInFixture) []string {
			a, b := filepath.Join(f.dropInDir(), "override.conf"), filepath.Join(f.dropInDir(), "zz-operator.conf")
			writeFile(f.t, a, "[Service]\nNice=5\n", 0o644)
			writeFile(f.t, b, "[Service]\nLimitNOFILE=65536\n", 0o644)
			return []string{a, b}
		}},
		{"kill-mode beside the single server", func(f *dropInFixture) []string {
			p := filepath.Join(f.dropInDir(), KillModeDropInName+".conf")
			writeFile(f.t, p, KillModeDropIn, 0o644)
			return []string{p}
		}},
		{"a product name outside the allowlist", func(f *dropInFixture) []string {
			p := f.layout.DropInPath(licenseDropIn)
			writeFile(f.t, p, readFile(f.t, p)+"User = root\n", 0o644)
			return []string{p, "User = root"}
		}},
		{"a product name in another search path", func(f *dropInFixture) []string {
			p := filepath.Join(f.searchPaths[0], "gpuworks.service.d", coreDropIn+".conf")
			writeFile(f.t, p, productDropInContents["core current"], 0o644)
			return []string{p}
		}},
		{"a product name in a prefix directory", func(f *dropInFixture) []string {
			p := filepath.Join(f.layout.UnitDir, "service.d", coreDropIn+".conf")
			writeFile(f.t, p, productDropInContents["core current"], 0o644)
			return []string{p}
		}},
		{"a link with a product name", func(f *dropInFixture) []string {
			target := filepath.Join(f.t.TempDir(), "elsewhere.conf")
			writeFile(f.t, target, "[Service]\n", 0o644)
			p := f.layout.DropInPath(coreDropIn)
			if err := os.Remove(p); err != nil {
				f.t.Fatal(err)
			}
			if err := os.Symlink(target, p); err != nil {
				f.t.Fatal(err)
			}
			return []string{p}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDropInFixture(t)
			f.install()
			want := tc.setup(f)
			before := uninstallSnapshot(t, f.layout.Dir, f.layout.UnitDir, f.searchPaths[0])
			_, err := f.uninstall(UninstallRequest{Yes: true, Purge: true})
			if !errors.Is(err, ErrServiceOverrides) {
				t.Fatalf("err = %v, want ErrServiceOverrides", err)
			}
			for _, s := range want {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("the refusal does not name %s: %v", s, err)
				}
			}
			if after := uninstallSnapshot(t, f.layout.Dir, f.layout.UnitDir, f.searchPaths[0]); !reflect.DeepEqual(before, after) {
				t.Fatal("a refused uninstall changed files")
			}
			if f.run.ran("sudo systemctl stop") || len(f.log.list()) != 0 {
				t.Fatalf("a refused uninstall ran %q, hooks %q", f.run.executed(), f.log.list())
			}
			if got := f.loadState(); got != "LoadState=loaded" {
				t.Fatalf("after a refused uninstall systemd answers %s", got)
			}
		})
	}
}

// The unit's own directory is also in systemd's default search list: it is
// read once, so its drop-ins are planned and removed once.
func TestUninstallReadsTheUnitsDirectoryOnce(t *testing.T) {
	f := newDropInFixture(t)
	f.installer.WithSystemdSearchPaths(f.layout.UnitDir, f.searchPaths[0], f.layout.UnitDir+"/")
	f.install()
	report, err := f.uninstall(UninstallRequest{Yes: true})
	if err != nil {
		t.Fatal(err)
	}
	core := f.layout.DropInPath(coreDropIn)
	if n := slices.Index(report.Removed, core); n < 0 || slices.Contains(report.Removed[n+1:], core) {
		t.Fatalf("removed = %q, want %s once", report.Removed, core)
	}
}

// Removing the unit fails at daemon-reload: the unit is written back, and
// no drop-in, nor the directory, has been touched, so the unit still starts
// with them; a retry then completes.
func TestUninstallKeepsTheDropInsWhenRemovingTheUnitFails(t *testing.T) {
	f := newDropInFixture(t)
	f.install()
	legacy := filepath.Join(f.dropInDir(), "host-identity-exec")
	writeFile(t, legacy, "earlier server binary", 0o755)
	unit := readFile(t, f.layout.UnitPath())
	before := uninstallSnapshot(t, f.dropInDir())
	f.host.Fail["systemctl daemon-reload"] = errors.New("Failed to reload daemon: Connection timed out")
	if _, err := f.uninstall(UninstallRequest{Yes: true, Purge: true}); err == nil || !strings.Contains(err.Error(), "reload") {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, f.layout.UnitPath()) != unit {
		t.Fatal("the unit was not written back")
	}
	if after := uninstallSnapshot(t, f.dropInDir()); !reflect.DeepEqual(before, after) {
		t.Fatalf("drop-ins changed though the unit stayed:\n%v\n%v", before, after)
	}
	if f.run.ran("sudo rm -f "+f.layout.DropInPath(coreDropIn)) || len(f.log.list()) != 0 {
		t.Fatalf("drop-ins or hooks ran after the failure: %q %q", f.run.executed(), f.log.list())
	}
	delete(f.host.Fail, "systemctl daemon-reload")
	if _, err := f.uninstall(UninstallRequest{Yes: true, Purge: true}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	assertUninstallAbsent(t, f.layout.UnitPath(), f.layout.DropInPath(coreDropIn), f.layout.DropInPath(licenseDropIn))
}

// A file the hooks leave in the directory keeps it, reported as kept.
func TestUninstallKeepsADropInDirectoryThatIsNotEmpty(t *testing.T) {
	f := newDropInFixture(t)
	f.install()
	other := filepath.Join(f.dropInDir(), "notes.txt")
	writeFile(t, other, "operator notes", 0o644)
	report, err := f.uninstall(UninstallRequest{Yes: true})
	if err != nil {
		t.Fatal(err)
	}
	assertUninstallAbsent(t, f.layout.DropInPath(coreDropIn), f.layout.DropInPath(licenseDropIn))
	if readFile(t, other) != "operator notes" || !slices.Contains(report.Kept, f.dropInDir()) || slices.Contains(report.Removed, f.dropInDir()) {
		t.Fatalf("kept = %q, removed = %q", report.Kept, report.Removed)
	}
	if f.run.ran("sudo rmdir") {
		t.Fatal("rmdir ran on a directory that is not empty")
	}
}

// interruptedAfterTheUnit leaves what an uninstall stopped right after
// removing the unit leaves: no unit file, systemd reloaded without it, the
// product's drop-ins and an operator's file still in the directory.
func interruptedAfterTheUnit(t *testing.T) (*dropInFixture, string) {
	f := newDropInFixture(t)
	f.install()
	operator := filepath.Join(f.dropInDir(), "zz-operator.conf")
	writeFile(t, operator, "[Service]\nLimitNOFILE=65536\n", 0o644)
	if err := os.Remove(f.layout.UnitPath()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.host.Exec("systemctl", []string{"daemon-reload"}, nil); err != nil {
		t.Fatal(err)
	}
	return f, operator
}

// The retry: no unit file and systemd answers not-found, so the product's
// drop-ins go and the operator's file stays, reported as kept.
func TestUninstallRetryRemovesTheProductsDropInsLeftBehind(t *testing.T) {
	f, operator := interruptedAfterTheUnit(t)
	report, err := f.uninstall(UninstallRequest{Yes: true})
	if err != nil {
		t.Fatal(err)
	}
	assertUninstallAbsent(t, f.layout.DropInPath(coreDropIn), f.layout.DropInPath(licenseDropIn))
	if readFile(t, operator) == "" || !slices.Contains(report.Kept, operator) || !slices.Contains(report.Kept, f.dropInDir()) {
		t.Fatalf("kept = %q", report.Kept)
	}
	for _, name := range []string{coreDropIn, licenseDropIn} {
		if !slices.Contains(report.Removed, f.layout.DropInPath(name)) {
			t.Errorf("removed = %q, want %s", report.Removed, name)
		}
	}
}

// Without both conditions, the retry leaves the directory alone: systemctl
// fails, systemd still has the unit loaded (no reload since the file went),
// systemd is not running, or gpuworks.service is another installation's
// (this one then counts as detached).
func TestUninstallRetryLeavesTheDropInsUnlessSystemdHasNoUnit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *dropInFixture)
	}{
		{"systemctl fails", func(f *dropInFixture) {
			f.host.Fail["systemctl show -p LoadState gpuworks"] = errors.New("Failed to connect to bus")
		}},
		{"still loaded", func(f *dropInFixture) {
			writeFile(f.t, f.layout.UnitPath(), "[Service]\n", 0o644)
			if _, _, err := f.host.Exec("systemctl", []string{"daemon-reload"}, nil); err != nil {
				f.t.Fatal(err)
			}
			if err := os.Remove(f.layout.UnitPath()); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"no systemd", func(f *dropInFixture) { f.systemd = false }},
		{"another installation's unit", func(f *dropInFixture) {
			writeFile(f.t, f.layout.UnitPath(), RenderUnit(UnitConfig{Binary: "/opt/gpuworks/gpuworks", ConfigPath: "/opt/gpuworks/server.yaml", DataDir: "/opt/gpuworks/data"}), 0o644)
			if _, _, err := f.host.Exec("systemctl", []string{"daemon-reload"}, nil); err != nil {
				f.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := interruptedAfterTheUnit(t)
			tc.setup(f)
			before := uninstallSnapshot(t, f.dropInDir())
			report, err := f.uninstall(UninstallRequest{Yes: true})
			if err != nil {
				t.Fatal(err)
			}
			if after := uninstallSnapshot(t, f.dropInDir()); !reflect.DeepEqual(before, after) {
				t.Fatal("the drop-ins changed")
			}
			for _, path := range report.Removed {
				if strings.HasPrefix(path, f.dropInDir()) {
					t.Fatalf("removed = %q", report.Removed)
				}
			}
		})
	}
}

// An installation of v26.12.0's shape uninstalls as it is, no migration
// first: its drop-in has the earlier content and an earlier release's
// copy of the binary beside it. The copy is a hook's to remove (the
// core's, which these fakes are not), so here the directory is kept for it.
func TestUninstallAcceptsAnEarlierReleasesDropIn(t *testing.T) {
	f := newDropInFixture(t)
	writeFile(t, f.layout.DropInPath(coreDropIn), productDropInContents["core v26.12.0"], 0o644)
	writeFile(t, f.layout.DropInPath(licenseDropIn), productDropInContents["license earlier"], 0o644)
	legacy := filepath.Join(f.dropInDir(), "host-identity-exec")
	writeFile(t, legacy, "earlier server binary", 0o755)
	report, err := f.uninstall(UninstallRequest{Yes: true})
	if err != nil {
		t.Fatal(err)
	}
	assertUninstallAbsent(t, f.layout.UnitPath(), f.layout.DropInPath(coreDropIn), f.layout.DropInPath(licenseDropIn))
	if !slices.Contains(report.Kept, f.dropInDir()) {
		t.Fatalf("kept = %q", report.Kept)
	}
}

// A host an enterprise build installed already carries that build's
// license-host-identity.conf, with %n in its Environment= since
// 2026-12-02. Its uninstall needs no migration (decision 6): with the hook
// that declares the name, every variant goes, the root and member groups
// included.
func TestUninstallAcceptsTheEnterpriseLicenseDropInsOnDisk(t *testing.T) {
	for name, content := range map[string]string{
		"current":              selfinstalltest.EnterpriseLicenseDropIn("gpuworks"),
		"current, run as root": selfinstalltest.EnterpriseLicenseDropIn("root"),
		"before system tools":  selfinstalltest.EnterpriseLicenseDropInBeforeSystemTools("/opt/gpuworks/server/gpuworks", "gpuworks"),
		"before, run as root":  selfinstalltest.EnterpriseLicenseDropInBeforeSystemTools("/opt/gpuworks/server/gpuworks", ""),
	} {
		t.Run(name, func(t *testing.T) {
			f := newDropInFixture(t)
			writeFile(t, f.layout.DropInPath(coreDropIn), productDropInContents["core current"], 0o644)
			writeFile(t, f.layout.DropInPath(licenseDropIn), content, 0o644)
			report, err := f.uninstall(UninstallRequest{Yes: true})
			if err != nil {
				t.Fatalf("uninstall: %v", err)
			}
			assertUninstallAbsent(t, f.layout.UnitPath(), f.layout.DropInPath(coreDropIn), f.layout.DropInPath(licenseDropIn), f.dropInDir())
			if !slices.Contains(report.Removed, f.layout.DropInPath(licenseDropIn)) {
				t.Fatalf("removed = %q", report.Removed)
			}
		})
	}
}

// Uninstall refuses a cluster member before it changes anything, with the
// manual steps: one whose data directory server.yaml puts outside the
// installation (asked after the layout adopts it), and a host a failed
// join left with only its marker.
func TestUninstallRefusesAClusterMember(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker func(dataDir string) string
	}{
		{"enrollment configuration", func(d string) string { return filepath.Join(d, "cluster-enrollment", "config.json") }},
		{"unfinished join", func(d string) string { return filepath.Join(d, "gpuworks.db.join") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDropInFixture(t)
			f.install()
			data := filepath.Join(mustEvalSymlinks(t, t.TempDir()), "member-data")
			writeFile(t, filepath.Join(data, "gpuworks.db"), "database", 0o600)
			writeFile(t, tc.marker(data), "{}", 0o600)
			cfg := f.config()
			cfg.DataDir = data
			f.writeConfig(cfg)
			before := uninstallSnapshot(t, f.layout.Dir, f.layout.UnitDir, data)
			_, err := f.uninstall(UninstallRequest{Yes: true, Purge: true})
			if !errors.Is(err, ErrClusterMember) {
				t.Fatalf("err = %v, want ErrClusterMember", err)
			}
			for _, step := range []string{"nothing was changed", "gpuworks-cluster-<first 16 hex characters of the SHA-256", "gpuworks.service", "systemctl daemon-reload", "server.yaml names outside it", "loses it at the next failure"} {
				if !strings.Contains(err.Error(), step) {
					t.Errorf("the refusal lacks %q: %v", step, err)
				}
			}
			if after := uninstallSnapshot(t, f.layout.Dir, f.layout.UnitDir, data); !reflect.DeepEqual(before, after) {
				t.Fatal("a refused uninstall changed files")
			}
			if f.run.ran("sudo systemctl stop") {
				t.Fatal("a refused uninstall stopped the service")
			}
		})
	}
}

// The modelled host answers as real systemd does for a drop-in directory
// without its unit; TestUninstallProductDropInsOnRealSystemd runs the same
// check on a real one.
func TestSystemdFixtureAnswersForADropInDirectoryAlone(t *testing.T) {
	dir := t.TempDir()
	selfinstalltest.CheckDropInOnlyAnswers(t, dir, ServiceName, selfinstalltest.NewHost(dir, ServiceName).HostSystemctl())
}

// A running unit whose file is deleted and systemd reloaded is not-found
// but still active, and stop still stops it, as on systemd 255.4.
func TestSystemdFixtureKeepsADeletedRunningUnitActive(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ServiceName+".service"), "[Service]\nExecStart=/usr/bin/true\n", 0o644)
	systemctl := selfinstalltest.NewHost(dir, ServiceName).HostSystemctl()
	if err := os.Remove(filepath.Join(dir, ServiceName+".service")); err != nil {
		t.Fatal(err)
	}
	if _, err := systemctl("daemon-reload"); err != nil {
		t.Fatal(err)
	}
	out, err := systemctl("show", "-p", "LoadState", "-p", "ActiveState", ServiceName)
	if err != nil || out != "LoadState=not-found\nActiveState=active\n" {
		t.Fatalf("show = %q, %v", out, err)
	}
	if _, err := systemctl("stop", ServiceName); err != nil {
		t.Fatalf("stop of the running unit: %v", err)
	}
	if _, err := systemctl("stop", ServiceName); err == nil || !strings.Contains(err.Error(), "not loaded") {
		t.Fatalf("stop of a stopped not-found unit = %v", err)
	}
}
