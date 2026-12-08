package extmodule

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	cmds   []string
}

func (r *hostRunner) Run(ctx context.Context, cmd selfinstall.Command) error {
	_, err := r.Output(ctx, cmd)
	return err
}

func (r *hostRunner) Output(_ context.Context, cmd selfinstall.Command) (string, error) {
	r.cmds = append(r.cmds, cmd.String())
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

// deviceHook is an extension's install hook that writes a drop-in for the
// server's unit through selfinstall.WriteDropIn, with content inside
// selfinstall.CheckDropInContent's allowlist, and declares its name
// (selfinstall.DropInOwner) unless undeclared is set.
type deviceHook struct{ undeclared bool }

const deviceDropIn = "acme-device"

func (d deviceHook) Install(ctx context.Context, run selfinstall.Runner, layout selfinstall.Layout, _ string) error {
	return selfinstall.WriteDropIn(ctx, run, layout, d, deviceDropIn,
		"# Written by acme install.\n[Service]\nEnvironment=ACME_DEVICE_DIR=/run/acme\nExecStartPre=-+/usr/bin/install -d -m 0755 /run/acme\n")
}

func (deviceHook) Uninstall(ctx context.Context, run selfinstall.Runner, layout selfinstall.Layout) error {
	return selfinstall.RemoveDropIn(ctx, run, layout, deviceDropIn)
}

func (d deviceHook) DropIns() []string {
	if d.undeclared {
		return nil
	}
	return []string{deviceDropIn}
}

// systemdInstallation lays down what `gpuworks install` leaves under
// systemd: the binary, server.yaml and the unit running the binary as the
// service account, loaded and started on a modelled host.
func systemdInstallation(t *testing.T) (selfinstall.Layout, *hostRunner) {
	t.Helper()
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
	unit := selfinstall.RenderUnit(selfinstall.UnitConfig{Binary: layout.Binary(), ConfigPath: layout.ConfigPath(), DataDir: layout.DataDir, ServiceUser: selfinstall.DefaultServiceUser})
	if err := os.WriteFile(layout.UnitPath(), []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	return layout, &hostRunner{host: selfinstalltest.NewHost(layout.UnitDir, selfinstall.ServiceName), binary: layout.Binary()}
}

func uninstallWith(t *testing.T, layout selfinstall.Layout, run *hostRunner, hook selfinstall.InstallHook) (selfinstall.UninstallReport, error) {
	deps := selfinstall.Deps{
		Run:            run,
		Euid:           func() int { return 1000 },
		SystemdRunning: func() bool { return true },
		HasBinary:      func(string) bool { return true },
		StopTimeout:    time.Second,
	}
	streams := &selfinstall.IO{In: strings.NewReader(""), Out: io.Discard, Err: &bytes.Buffer{}, IsTerminal: func() bool { return false }}
	return selfinstall.New(layout, deps, streams).WithHooks(hook).WithSystemdSearchPaths(t.TempDir()).
		Uninstall(context.Background(), selfinstall.UninstallRequest{Yes: true, KeepResources: true}, nil)
}

// An extension's install hook that writes a drop-in for the server's unit
// through selfinstall.WriteDropIn, declares its name
// (selfinstall.DropInOwner) and keeps the content inside
// selfinstall.CheckDropInContent leaves a systemd installation that
// uninstall removes: the drop-in is the product's, goes once the unit is
// gone, and its directory with it. Left undeclared, WriteDropIn refuses it
// at install and writes nothing; an operator's override beside a declared
// one still refuses the uninstall
// (docs/dev/extensions.md, docs/adr/0113-uninstall-removes-product-drop-ins.md).
//
//	go test ./internal/testenv/extmodule/ -run TestAnInstallHooksDeclaredDropInDoesNotBlockUninstall
func TestAnInstallHooksDeclaredDropInDoesNotBlockUninstall(t *testing.T) {
	t.Run("declared", func(t *testing.T) {
		layout, run := systemdInstallation(t)
		hook := deviceHook{}
		if err := hook.Install(context.Background(), run, layout, selfinstall.DefaultServiceUser); err != nil {
			t.Fatal(err)
		}
		report, err := uninstallWith(t, layout, run, hook)
		if err != nil {
			t.Fatalf("uninstall: %v", err)
		}
		dropIn := layout.DropInPath(deviceDropIn)
		for _, path := range []string{layout.UnitPath(), dropIn, filepath.Dir(dropIn), layout.Binary()} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s remains after uninstall: %v", path, err)
			}
		}
		if !slices.Contains(report.Removed, dropIn) || !slices.Contains(report.Removed, filepath.Dir(dropIn)) {
			t.Errorf("removed = %q", report.Removed)
		}
	})
	t.Run("undeclared", func(t *testing.T) {
		layout, run := systemdInstallation(t)
		err := deviceHook{undeclared: true}.Install(context.Background(), run, layout, selfinstall.DefaultServiceUser)
		if err == nil || !strings.Contains(err.Error(), deviceDropIn) {
			t.Fatalf("install of an undeclared drop-in = %v", err)
		}
		if len(run.cmds) != 0 {
			t.Fatalf("a refused drop-in ran %q", run.cmds)
		}
		if _, err := os.Lstat(filepath.Dir(layout.DropInPath(deviceDropIn))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a refused drop-in left its directory: %v", err)
		}
	})
	t.Run("beside an operator override", func(t *testing.T) {
		layout, run := systemdInstallation(t)
		hook := deviceHook{}
		if err := hook.Install(context.Background(), run, layout, selfinstall.DefaultServiceUser); err != nil {
			t.Fatal(err)
		}
		operator := filepath.Join(filepath.Dir(layout.DropInPath(deviceDropIn)), "zz-operator.conf")
		if err := os.WriteFile(operator, []byte("[Service]\nLimitNOFILE=65536\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := uninstallWith(t, layout, run, hook)
		if !errors.Is(err, selfinstall.ErrServiceOverrides) || !strings.Contains(err.Error(), operator) {
			t.Fatalf("err = %v", err)
		}
		for _, path := range []string{layout.UnitPath(), layout.DropInPath(deviceDropIn), operator, layout.Binary()} {
			if _, err := os.Lstat(path); err != nil {
				t.Errorf("a refused uninstall removed %s: %v", path, err)
			}
		}
	})
}
