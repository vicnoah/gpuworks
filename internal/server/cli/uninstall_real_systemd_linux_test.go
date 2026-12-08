//go:build linux

package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/server/selfinstall/selfinstalltest"
)

// realSystemdEnv opts a host in to TestUninstallProductDropInsOnRealSystemd,
// which installs and uninstalls gpuworks.service in /etc/systemd/system: a
// throwaway machine whose pid 1 is systemd, run as root. GitHub's test job
// sets it in its root step; nothing else does.
const realSystemdEnv = "GPUWORKS_TEST_REAL_SYSTEMD"

// realSystemdLicenseHook stands in for the enterprise license hook on a real
// host: a second product drop-in, written through WriteDropIn and declared,
// with the enterprise edition's own content (%n in Environment= and in its
// steps, which run system tools only). Its steps leave
// /run/gpuworks-ee/host-identity.gpuworks.service/ behind, root's with two
// 0440 copies; the machine is thrown away, and /run is cleared at a reboot.
type realSystemdLicenseHook struct{}

func (realSystemdLicenseHook) Install(ctx context.Context, run selfinstall.Runner, layout selfinstall.Layout, _ string) error {
	return selfinstall.WriteDropIn(ctx, run, layout, realSystemdLicenseHook{}, licenseHookDropIn, selfinstalltest.EnterpriseLicenseDropIn(selfinstall.DefaultCredentialGroup))
}

func (realSystemdLicenseHook) Uninstall(ctx context.Context, run selfinstall.Runner, layout selfinstall.Layout) error {
	return selfinstall.RemoveDropIn(ctx, run, layout, licenseHookDropIn)
}

func (realSystemdLicenseHook) DropIns() []string { return []string{licenseHookDropIn} }

// The command-line install under a real systemd, with the build's real
// hooks and a declared second drop-in, leaves an installation that the
// command-line uninstall removes, unit, drop-ins and their directory
// included; with an operator's override beside them uninstall refuses and
// changes nothing (docs/adr/0113-uninstall-removes-product-drop-ins.md).
// Before installing, it checks systemd's answers for a drop-in directory
// without its unit against those selfinstalltest.Host gives.
//
// GitHub's test job (first shard) runs it as root on its ubuntu-24.04
// machine, from a test binary the runner account builds:
//
//	sudo GPUWORKS_TEST_STRICT=1 GPUWORKS_TEST_REAL_SYSTEMD=1 ./cli.test -test.run '^TestUninstallProductDropInsOnRealSystemd$' -test.v
//
// GPUWORKS_KEEP_ON_FAILURE=1 keeps a failed run's installation and unit for
// inspection.
func TestUninstallProductDropInsOnRealSystemd(t *testing.T) {
	if os.Getenv(realSystemdEnv) != "1" {
		t.Skip(realSystemdEnv + "=1 is not set; GitHub's root step runs this on a throwaway systemd machine")
	}
	if os.Geteuid() != 0 {
		t.Fatal(realSystemdEnv + "=1 needs root")
	}
	if info, err := os.Stat("/run/systemd/system"); err != nil || !info.IsDir() {
		t.Fatalf(realSystemdEnv+"=1 needs systemd as pid 1 (/run/systemd/system: %v)", err)
	}
	const unitDir = "/etc/systemd/system"
	unitPath := filepath.Join(unitDir, selfinstall.ServiceName+".service")
	dropInDir := unitPath + ".d"
	for _, path := range []string{unitPath, dropInDir} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s already exists on this machine: %v", path, err)
		}
	}
	systemctl := func(args ...string) (string, error) {
		out, err := exec.Command("systemctl", args...).CombinedOutput()
		return string(out), err
	}
	selfinstalltest.CheckDropInOnlyAnswers(t, unitDir, selfinstall.ServiceName, systemctl)

	// What install runs of the installed binary is the server's (TestMain).
	t.Setenv(installedServerEnv, "1")
	opt := Options{InstallHooks: []selfinstall.InstallHook{realSystemdLicenseHook{}}}
	t.Run("product drop-ins", func(t *testing.T) {
		dir := realSystemdInstall(t, opt)
		assertDropIns(t, dropInDir, hostIdentityDropIn+".conf", licenseHookDropIn+".conf")
		if err := uninstallCommand(context.Background(), []string{"--dir", dir, "--purge", "--yes"}, opt); err != nil {
			t.Fatalf("uninstall: %v", err)
		}
		for _, path := range []string{unitPath, dropInDir, filepath.Join(dropInDir, hostIdentityDropIn+".conf"), filepath.Join(dropInDir, licenseHookDropIn+".conf")} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s remains after uninstall: %v", path, err)
			}
		}
		assertLoadState(t, "LoadState=not-found")
	})
	t.Run("an operator override", func(t *testing.T) {
		dir := realSystemdInstall(t, opt)
		operator := filepath.Join(dropInDir, "zz-operator.conf")
		if err := os.WriteFile(operator, []byte("[Service]\nLimitNOFILE=65536\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := systemctl("daemon-reload"); err != nil {
			t.Fatalf("daemon-reload: %v: %s", err, out)
		}
		err := uninstallCommand(context.Background(), []string{"--dir", dir, "--purge", "--yes"}, opt)
		if err == nil || !strings.Contains(err.Error(), operator) {
			t.Fatalf("uninstall with %s = %v", operator, err)
		}
		assertLoadState(t, "LoadState=loaded")
		assertDropIns(t, dropInDir, hostIdentityDropIn+".conf", licenseHookDropIn+".conf", "zz-operator.conf")
		if _, err := os.Stat(filepath.Join(dir, installedServerName)); err != nil {
			t.Fatalf("a refused uninstall removed the installation: %v", err)
		}
		// The operator's own cleanup, then the uninstall that leaves the
		// machine as it was.
		if err := os.Remove(operator); err != nil {
			t.Fatal(err)
		}
		if out, err := systemctl("daemon-reload"); err != nil {
			t.Fatalf("daemon-reload: %v: %s", err, out)
		}
		if err := uninstallCommand(context.Background(), []string{"--dir", dir, "--purge", "--yes"}, opt); err != nil {
			t.Fatalf("uninstall after the override went: %v", err)
		}
		assertLoadState(t, "LoadState=not-found")
	})
}

// realSystemdInstall runs `gpuworks install` under systemd into a fresh
// directory, for a fresh service account, and checks the unit is loaded and
// running. Cleanup removes what is left unless GPUWORKS_KEEP_ON_FAILURE=1
// keeps a failed run's.
func realSystemdInstall(t *testing.T, opt Options) string {
	t.Helper()
	// A fresh parent under / rather than /opt: GitHub's runner image gives
	// /opt a default ACL, every directory made in it inherits that, and
	// install rightly refuses a tree with ACL grants it did not set.
	parent, err := os.MkdirTemp("/", "gpuworks-real-systemd-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "gpuworks")
	suffix := make([]byte, 3)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	account := "gwtest" + hex.EncodeToString(suffix)
	t.Cleanup(func() {
		if t.Failed() && os.Getenv("GPUWORKS_KEEP_ON_FAILURE") == "1" {
			t.Logf("kept %s, account %s and gpuworks.service for inspection", parent, account)
			return
		}
		_ = exec.Command("systemctl", "stop", selfinstall.ServiceName).Run()
		_ = exec.Command("systemctl", "disable", selfinstall.ServiceName).Run()
		_ = os.Remove("/etc/systemd/system/gpuworks.service")
		_ = os.RemoveAll("/etc/systemd/system/gpuworks.service.d")
		_ = exec.Command("systemctl", "daemon-reload").Run()
		_ = os.RemoveAll(parent)
		_ = exec.Command("userdel", account).Run()
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	if err := installCommand(context.Background(), []string{"--dir", dir, "--service-user", account, "--addr", addr, "--quiet"}, opt); err != nil {
		out, _ := exec.Command("journalctl", "-u", selfinstall.ServiceName, "--no-pager", "-n", "80").CombinedOutput()
		t.Fatalf("install: %v\njournal:\n%s", err, out)
	}
	out, err := exec.Command("systemctl", "show", "-p", "LoadState", "-p", "ActiveState", selfinstall.ServiceName).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "LoadState=loaded") || !strings.Contains(string(out), "ActiveState=active") {
		t.Fatalf("after install systemd answers %q, %v", out, err)
	}
	return dir
}

func assertLoadState(t *testing.T, want string) {
	t.Helper()
	out, err := exec.Command("systemctl", "show", "-p", "LoadState", selfinstall.ServiceName).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != want {
		t.Fatalf("systemctl show -p LoadState gpuworks = %q, %v; want %s", out, err, want)
	}
}

func assertDropIns(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".conf") {
			got = append(got, e.Name())
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s holds %q, want %q", dir, got, want)
	}
}
