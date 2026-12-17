package installscript

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallScriptRefusesKubeManagedStateDirBeforeWritingConf(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	for _, tool := range []string{"sh", "cat", "cp", "sed", "mkdir", "rm", "chmod", "mv", "printf", "echo", "nohup", "tr", "awk"} {
		real, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("no %s", tool)
		}
		if err := os.Symlink(real, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("uname", `case "$1" in -m) echo x86_64 ;; -s) echo Linux ;; esac`)
	stub("id", `case "$1" in -u) echo 998 ;; -g) echo 998 ;; esac`)
	// Fake agent binary writes gpuworks-agent.conf if configure is ever called.
	stub("curl", `while [ $# -gt 0 ]; do [ "$1" = "-o" ] && printf '#!/bin/sh\nmkdir -p "$STATE_DIR"\necho CALLED > "$STATE_DIR/gpuworks-agent.conf"\nexit 0\n' > "$2"; shift; done`)

	stateDir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "kube-node-token.json"), []byte(`{"node_uuid":"n-1","node_token":"tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(filepath.Join(dir, "sh"), "-c", Script, "install.sh", "--server", "http://gw:8800", "--token", "manual-tok", "--install-dir", stateDir, "--no-systemd")
	cmd.Env = []string{"PATH=" + dir, "HOME=" + home, "GPUWORKS_NO_SYSTEMD=1"}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("install.sh succeeded despite kube-node-token.json; output:\n%s", out)
	}
	if !strings.Contains(string(out), "kube-node-token.json") {
		t.Fatalf("expected kube-node-token.json refusal message, got:\n%s", out)
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, "gpuworks-agent.conf")); !os.IsNotExist(statErr) {
		t.Fatalf("install.sh must refuse BEFORE writing gpuworks-agent.conf (statErr=%v)", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, "gpuworks-agent")); !os.IsNotExist(statErr) {
		t.Fatalf("install.sh must refuse BEFORE downloading or replacing gpuworks-agent binary (statErr=%v)", statErr)
	}
}
