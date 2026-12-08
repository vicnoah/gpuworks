package extmodule

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/cli"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
)

// acmeHelperHook is acme's install hook for its database helper, as the
// enterprise build's HelperHook is: it installs the helper that travels with
// the binary running it beside the installed binary, with install(1)
// through the runner.
type acmeHelperHook struct{ source string }

func (h acmeHelperHook) Install(ctx context.Context, run selfinstall.Runner, layout selfinstall.Layout, _ string) error {
	return run.Run(ctx, selfinstall.Command{Path: "install", Args: []string{"-m", "0755", h.source, filepath.Join(layout.Dir, "gpuworks-dqlite")}, Sudo: true})
}

func (acmeHelperHook) Uninstall(context.Context, selfinstall.Runner, selfinstall.Layout) error {
	return nil
}

// acme's release B upgrades an installation of release A with B's binary,
// whose hook installs B's helper, and B does not come up: the rollback puts
// A's binary and A's helper back, byte for byte, and the history records the
// rollback (GWKS-698; docs/adr/0108 decision 2, amended 2026-12-04). Real
// processes: the installed and staged binaries are this test binary as the
// community build, the hook's install(1) is the system's, and the installer
// is acme's from cli.Options.
//
//	go test ./internal/testenv/extmodule/ -run TestAcmeRollbackRestoresTheHelperAndRecordsIt
func TestAcmeRollbackRestoresTheHelperAndRecordsIt(t *testing.T) {
	layout := acmeInstallation(t)
	unit := selfinstall.RenderUnit(selfinstall.UnitConfig{Binary: layout.Binary(), ConfigPath: layout.ConfigPath(), DataDir: layout.DataDir})
	if err := os.WriteFile(layout.UnitPath(), []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.Binary(), []byte(serverScript(t, "community", "v1.0.0")), 0o755); err != nil {
		t.Fatal(err)
	}
	oldHelper := "#!/bin/sh\necho release A's database helper, protocol 1\n"
	helper := filepath.Join(layout.Dir, "gpuworks-dqlite")
	if err := os.WriteFile(helper, []byte(oldHelper), 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(filepath.Dir(layout.Dir), "release-b-gpuworks-dqlite")
	if err := os.WriteFile(source, []byte("#!/bin/sh\necho release B's database helper, protocol 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	archive := releaseArchive(t, "v2.0.0", map[string]string{"gpuworks": serverScript(t, "community", "v2.0.0")})
	opt := cli.Options{InstallHooks: []selfinstall.InstallHook{acmeHelperHook{source: source}}}
	f := conversionFixtureFor(layout, archive, opt)
	f.health = errors.New("release B refuses release A's helper")

	report, err := f.upgrade(t)
	if err == nil || !report.RolledBack {
		t.Fatalf("upgrade = %+v, %v\n%s", report, err, f.err.String())
	}
	if !f.run.ran("sudo install -m 0755 " + source) {
		t.Fatalf("the hook did not install B's helper: %v", f.run.cmds)
	}
	if got := read(t, helper); got != oldHelper {
		t.Fatalf("helper after the rollback = %q, want A's byte for byte", got)
	}
	if info, err := os.Stat(helper); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("helper after the rollback = %v, %v; want it executable", info, err)
	}
	if !strings.Contains(read(t, layout.Binary()), releaseEnv+"=v1.0.0") {
		t.Fatalf("binary after the rollback = %q", read(t, layout.Binary()))
	}
	entries := history(t, layout)
	if len(entries) != 1 || entries[0].Result != "failed" || !entries[0].RolledBack {
		t.Fatalf("history = %+v, want a failure with rolled_back", entries)
	}
}
