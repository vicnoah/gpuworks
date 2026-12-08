package selfinstall

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// systemdAnalyze is systemd-analyze on a host with systemd's own units, which
// verify resolves the unit's dependencies against. Without it the test is
// skipped, and fails under GPUWORKS_TEST_STRICT=1.
func systemdAnalyze(t *testing.T) string {
	t.Helper()
	missing := func(why string) {
		if os.Getenv("GPUWORKS_TEST_STRICT") == "1" {
			t.Fatalf("systemd-analyze verify is required under GPUWORKS_TEST_STRICT=1: %s", why)
		}
		t.Skip(why)
	}
	path, err := exec.LookPath("systemd-analyze")
	if err != nil {
		missing("systemd-analyze is not installed")
	}
	for _, dir := range []string{"/usr/lib/systemd/system", "/lib/systemd/system"} {
		if _, err := os.Stat(filepath.Join(dir, "sysinit.target")); err == nil {
			return path
		}
	}
	missing("the host has no systemd units to verify against")
	return ""
}

// verifyUnit runs systemd-analyze verify on the server's unit with dropIn as
// its kill-mode.conf, in a unit directory searched before the host's, and
// returns the lines that name the unit or its drop-in.
func verifyUnit(t *testing.T, analyze, dropIn string) []string {
	t.Helper()
	root := t.TempDir()
	binary := filepath.Join(root, "gpuworks")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	units := filepath.Join(root, "units")
	unitPath := filepath.Join(units, ServiceName+".service")
	dropInPath := filepath.Join(units, ServiceName+".service.d", "kill-mode.conf")
	if err := os.MkdirAll(filepath.Dir(dropInPath), 0o755); err != nil {
		t.Fatal(err)
	}
	unit := RenderUnit(UnitConfig{Binary: binary, ConfigPath: filepath.Join(root, "server.yaml"), DataDir: filepath.Join(root, "data")})
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dropInPath, []byte(dropIn), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(analyze, "verify", "--man=no", unitPath)
	// The trailing ":" keeps systemd's own directories after this one.
	cmd.Env = append(os.Environ(), "SYSTEMD_UNIT_PATH="+units+":")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("systemd-analyze verify: %v\n%s", err, out)
	}
	// Other units installed on the host may draw warnings of their own.
	var ours []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, root) || strings.Contains(line, ServiceName+".service") {
			ours = append(ours, line)
		}
	}
	return ours
}

// The rendered unit and the drop-in the cluster upgrade writes are both
// accepted by systemd. A drop-in systemd cannot parse shows that verify read
// the drop-in at all.
func TestRenderedUnitAndKillModeDropInPassSystemdVerify(t *testing.T) {
	analyze := systemdAnalyze(t)
	if lines := verifyUnit(t, analyze, KillModeDropIn); len(lines) != 0 {
		t.Fatalf("systemd-analyze verify objects to the unit or its drop-in:\n%s", strings.Join(lines, "\n"))
	}
	lines := verifyUnit(t, analyze, "[Service]\nKillMode=bogus\n")
	if len(lines) == 0 || !strings.Contains(strings.Join(lines, "\n"), "kill-mode.conf") {
		t.Fatalf("verify did not read the drop-in: %q", lines)
	}
}
