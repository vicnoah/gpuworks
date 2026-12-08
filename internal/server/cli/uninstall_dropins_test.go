package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/server/selfinstall/selfinstalltest"
	"gpuworks.ai/gpuworks/internal/server/serverconfig"
)

// hostRunner is the installer's runner on a modelled systemd host
// (selfinstalltest.Host): systemctl and the file commands act on the
// host's unit directory, the installed binary answers `version`, the
// process table holds no server, and any other command fails.
type hostRunner struct {
	host   *selfinstalltest.Host
	binary string
	mu     sync.Mutex
	cmds   []string
}

func (r *hostRunner) Run(ctx context.Context, cmd selfinstall.Command) error {
	_, err := r.Output(ctx, cmd)
	return err
}

func (r *hostRunner) Output(_ context.Context, cmd selfinstall.Command) (string, error) {
	r.mu.Lock()
	r.cmds = append(r.cmds, cmd.String())
	r.mu.Unlock()
	if out, handled, err := r.host.Exec(cmd.Path, cmd.Args, cmd.Stdin); handled {
		return strings.TrimSpace(out), err
	}
	switch {
	case cmd.Path == r.binary && slices.Equal(cmd.Args, []string{"version"}):
		return "gpuworks v26.12.0 (deadbeef, 2026-12-01)", nil
	case cmd.Path == "ps" && slices.Equal(cmd.Args, []string{"-ww", "-axo", "pid=,command="}):
		return "1 /sbin/init", nil
	}
	return "", fmt.Errorf("%s: not expected on this host", cmd)
}

// licenseHook stands in for the enterprise license hook: it writes the
// license-host-identity drop-in, with the enterprise edition's own content,
// through WriteDropIn and declares it.
type licenseHook struct{}

const licenseHookDropIn = "license-host-identity"

func (licenseHook) Install(ctx context.Context, run selfinstall.Runner, layout selfinstall.Layout, _ string) error {
	return selfinstall.WriteDropIn(ctx, run, layout, licenseHook{}, licenseHookDropIn, selfinstalltest.EnterpriseLicenseDropIn(selfinstall.DefaultCredentialGroup))
}

func (licenseHook) Uninstall(ctx context.Context, run selfinstall.Runner, layout selfinstall.Layout) error {
	return selfinstall.RemoveDropIn(ctx, run, layout, licenseHookDropIn)
}

func (licenseHook) DropIns() []string { return []string{licenseHookDropIn} }

// systemdInstall lays down what `gpuworks install` leaves under systemd —
// the binary, server.yaml, the unit, loaded and started — with hooks the
// build's installHooks assembles (the real core host identity hook first),
// their Install run against the host so their drop-ins are on disk.
func systemdInstall(t *testing.T, opt Options) (selfinstall.Layout, *hostRunner, []selfinstall.InstallHook) {
	t.Helper()
	linuxHook(t)
	canonical := func(dir string) string {
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	layout := selfinstall.NewLayout(filepath.Join(canonical(t.TempDir()), "server"), "", "")
	layout.UnitDir = canonical(t.TempDir())
	layout.LaunchdDir = canonical(t.TempDir())
	for _, dir := range []string{layout.Dir, layout.DataDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(layout.Binary(), []byte("server binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	if err := serverconfig.Write(layout.ConfigPath(), serverconfig.File{
		Listen:  serverconfig.Listen{Console: []string{addr}},
		DataDir: layout.DataDir,
		Log:     serverconfig.Log{File: layout.LogFile(), MaxSize: selfinstall.DefaultLogMaxSize, Keep: selfinstall.DefaultLogKeep},
	}, 0o664); err != nil {
		t.Fatal(err)
	}
	unit := selfinstall.RenderUnit(selfinstall.UnitConfig{Binary: layout.Binary(), ConfigPath: layout.ConfigPath(), DataDir: layout.DataDir, ServiceUser: selfinstall.DefaultServiceUser, ServiceGroup: selfinstall.DefaultCredentialGroup})
	if err := os.WriteFile(layout.UnitPath(), []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	run := &hostRunner{host: selfinstalltest.NewHost(layout.UnitDir, selfinstall.ServiceName), binary: layout.Binary()}
	hooks := opt.installHooks(layout)
	for _, hook := range hooks {
		if err := hook.Install(context.Background(), run, layout, selfinstall.DefaultServiceUser); err != nil {
			t.Fatal(err)
		}
	}
	return layout, run, hooks
}

func uninstallOnHost(t *testing.T, layout selfinstall.Layout, run *hostRunner, hooks []selfinstall.InstallHook) (selfinstall.UninstallReport, string, error) {
	t.Helper()
	deps := selfinstall.Deps{
		Run:            run,
		Euid:           func() int { return 1000 },
		SystemdRunning: func() bool { return true },
		HasBinary:      func(string) bool { return true },
		StopTimeout:    time.Second,
	}
	var out bytes.Buffer
	streams := &selfinstall.IO{In: strings.NewReader(""), Out: &out, Err: io.Discard, IsTerminal: func() bool { return false }}
	report, err := selfinstall.New(layout, deps, streams).WithHooks(hooks...).WithSystemdSearchPaths(t.TempDir()).
		Uninstall(context.Background(), selfinstall.UninstallRequest{Yes: true, KeepResources: true}, nil)
	return report, out.String(), err
}

// A systemd installation the build's own hooks set up uninstalls: the core
// host identity drop-in, a declared enterprise drop-in, and, for an
// installation of v26.12.0's shape, the earlier drop-in and the protected
// copy of the binary beside it, all go with the unit and the directory, each
// listed in the report (GWKS-610).
func TestUninstallRemovesTheBuildsDropIns(t *testing.T) {
	for _, shape := range []string{"current", "v26.12.0"} {
		t.Run(shape, func(t *testing.T) {
			layout, run, hooks := systemdInstall(t, Options{InstallHooks: []selfinstall.InstallHook{licenseHook{}}})
			dir := filepath.Dir(layout.DropInPath(hostIdentityDropIn))
			legacy := filepath.Join(dir, legacyHostIdentityExecutable)
			if shape == "v26.12.0" {
				earlier := "# Written by gpuworks install: reads the host identity facts only root may read.\n[Service]\n" +
					"ExecStartPre=-+" + legacy + " host-identity --write /run/gpuworks/host-identity.json --group gpuworks\n"
				if err := os.WriteFile(layout.DropInPath(hostIdentityDropIn), []byte(earlier), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(legacy, []byte("earlier server binary"), 0o555); err != nil {
					t.Fatal(err)
				}
			}
			report, plan, err := uninstallOnHost(t, layout, run, hooks)
			if err != nil {
				t.Fatalf("uninstall: %v\n%s", err, strings.Join(run.cmds, "\n"))
			}
			for _, path := range []string{layout.UnitPath(), layout.DropInPath(hostIdentityDropIn), layout.DropInPath(licenseHookDropIn), legacy, dir, layout.Binary()} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("%s remains: %v", path, err)
				}
			}
			for _, path := range []string{layout.UnitPath(), layout.DropInPath(hostIdentityDropIn), layout.DropInPath(licenseHookDropIn), dir} {
				if !slices.Contains(report.Removed, path) {
					t.Errorf("removed = %q, want %s", report.Removed, path)
				}
			}
			for _, name := range []string{hostIdentityDropIn, licenseHookDropIn} {
				if !strings.Contains(plan, "remove: "+layout.DropInPath(name)+"\n") {
					t.Errorf("the plan does not list %s:\n%s", name, plan)
				}
			}
		})
	}
}

// An operator's override beside the build's drop-ins still refuses, the
// file named, and nothing is removed.
func TestUninstallRefusesAnOperatorOverrideBesideTheBuildsDropIns(t *testing.T) {
	layout, run, hooks := systemdInstall(t, Options{})
	operator := filepath.Join(filepath.Dir(layout.DropInPath(hostIdentityDropIn)), "zz-operator.conf")
	if err := os.WriteFile(operator, []byte("[Service]\nLimitNOFILE=65536\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := uninstallOnHost(t, layout, run, hooks)
	if err == nil || !strings.Contains(err.Error(), operator) || strings.Contains(err.Error(), layout.DropInPath(hostIdentityDropIn)) {
		t.Fatalf("err = %v", err)
	}
	for _, path := range []string{layout.UnitPath(), layout.DropInPath(hostIdentityDropIn), operator, layout.Binary()} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("a refused uninstall removed %s: %v", path, err)
		}
	}
}

// The core hook declares the one name it writes, and its content is
// inside the allowlist for the service account and for root.
func TestHostIdentityHookDeclaresItsDropIn(t *testing.T) {
	if got := (hostIdentityHook{}).DropIns(); !slices.Equal(got, []string{hostIdentityDropIn}) {
		t.Fatalf("DropIns = %q", got)
	}
	for _, group := range []string{"gpuworks", ""} {
		content, err := hostIdentityDropInContent(group)
		if err != nil {
			t.Fatal(err)
		}
		if err := selfinstall.CheckDropInContent(content); err != nil {
			t.Fatalf("group %q: %v", group, err)
		}
	}
}
