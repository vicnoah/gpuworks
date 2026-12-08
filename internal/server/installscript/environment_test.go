package installscript

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestScriptRunsRecordedConfigurationWithoutInheritedOverrides(t *testing.T) {
	h := newLinuxHost(t)
	captured := filepath.Join(t.TempDir(), "launch-environment")
	stub := strings.TrimSuffix(linuxAgentStub, "exit 0\n") + `if [ "$1" = run ]; then
  printf '%s\n' "${GPUWORKS_SERVER-unset}" "${GPUWORKS_TOKEN-unset}" "${GPUWORKS_CONNECT_MODE-unset}" "${GPUWORKS_SERVER_DIAL_LISTEN-unset}" "${GPUWORKS_RUNTIME_DRIVER-unset}" "${GPUWORKS_RUNTIME_MOUNT_ROOT-unset}" "${GPUWORKS_UDOCKER_BUNDLE-unset}" "${GPUWORKS_TEST_KEEP-unset}" > "$CAPTURED"
fi
exit 0
`
	if err := os.WriteFile(h.uploaded, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	stale := []string{
		"CAPTURED=" + captured, "GPUWORKS_TEST_KEEP=kept",
		"GPUWORKS_SERVER=http://old.example", "GPUWORKS_TOKEN=old-token",
		"GPUWORKS_CONNECT_MODE=agent_dial", "GPUWORKS_SERVER_DIAL_LISTEN=127.0.0.1:1",
		"GPUWORKS_RUNTIME_DRIVER=udocker", "GPUWORKS_RUNTIME_MOUNT_ROOT=/old-mounts",
		"GPUWORKS_UDOCKER_BUNDLE=/old-bundle",
	}
	assertEnvironment := func() {
		t.Helper()
		// The agent has exited by the time the install or the restart
		// returns (runAndReap), so what it recorded is complete.
		data, err := os.ReadFile(captured)
		if err != nil {
			t.Fatalf("installed agent did not record its environment: %v", err)
		}
		if want := strings.Repeat("unset\n", 7) + "kept\n"; string(data) != want {
			t.Fatalf("agent inherited stale launch overrides: %q", data)
		}
	}
	if out, err := h.run(stale, "--token", "new-token", "--connect-mode", "server_dial", "--driver", "none", "--supervisor", "nohup"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	assertEnvironment()
	if err := os.Remove(captured); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(filepath.Join(h.bin, "sh"), filepath.Join(h.stateDir, "agent-restart.sh"))
	command.Env = append([]string{"PATH=" + h.bin, "CALLS=" + h.calls}, stale...)
	if out, err := runAndReap(t, command); err != nil {
		t.Fatalf("restart: %v\n%s", err, out)
	}
	assertEnvironment()
}
