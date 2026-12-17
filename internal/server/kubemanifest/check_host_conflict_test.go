package kubemanifest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckScriptDetectsHostAgentConflictInPrecheckAndVerify(t *testing.T) {
	runWithFakeKubectl := func(t *testing.T, script, fakeKubectl string) (string, int) {
		t.Helper()
		binDir := t.TempDir()
		kubectlPath := filepath.Join(binDir, "kubectl")
		if err := os.WriteFile(kubectlPath, []byte("#!/usr/bin/env bash\n"+fakeKubectl+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		scriptPath := filepath.Join(t.TempDir(), "check.sh")
		if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", scriptPath)
		cmd.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"), "GPUWORKS_CHECK_WAIT=1")
		out, err := cmd.CombinedOutput()
		code := 0
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				code = exitErr.ExitCode()
			} else {
				t.Fatalf("exec check.sh: %v", err)
			}
		}
		return string(out), code
	}

	t.Run("precheck exit 43 reports HOST_AGENT_CONFLICT", func(t *testing.T) {
		script, err := Precheck(precheckSample())
		if err != nil {
			t.Fatal(err)
		}
		fake := `
case "$*" in
  "get --raw /version") echo '{"gitVersion":"v1.30.0"}'; exit 0 ;;
  "get namespace "*) exit 0 ;;
  "apply -f -") cat >/dev/null; exit 0 ;;
  "delete "*) exit 0 ;;
  *"get daemonset "*) echo "1"; exit 0 ;;
  *"get pods "*) printf 'pre-pod-1\x1fgpu-node-1\x1f\x1fCrashLoopBackOff\x1f43\x1f\x1f\n'; exit 0 ;;
esac
exit 0`
		out, code := runWithFakeKubectl(t, script, fake)
		if code == 0 || !strings.Contains(out, "gpu-node-1") || !strings.Contains(out, "HOST_AGENT_CONFLICT") {
			t.Fatalf("precheck exit=%d out=%q, want non-zero with HOST_AGENT_CONFLICT", code, out)
		}
	})

	t.Run("verify reads GpuworksHostAgentConflict event", func(t *testing.T) {
		script, err := Verify("gpuworks-system")
		if err != nil {
			t.Fatal(err)
		}
		fake := `
case "$*" in
  "get --raw /version") echo '{"gitVersion":"v1.30.0"}'; exit 0 ;;
  *"get daemonset gpuworks-agent") exit 0 ;;
  *"get daemonset "*) echo "1"; exit 0 ;;
  *"get pods "*) printf 'agent-pod-1\x1fgpu-node-1\x1f\x1fCrashLoopBackOff\x1f1\x1f\x1f\n'; exit 0 ;;
  *"get events "*reason=GpuworksHostAgentConflict*) echo "state directory already belongs to a host-installed gpuworks agent (/opt/gpuworks/gpuworks-agent.conf exists)"; exit 0 ;;
esac
exit 0`
		out, code := runWithFakeKubectl(t, script, fake)
		if code == 0 || !strings.Contains(out, "gpu-node-1") || !strings.Contains(out, "HOST_AGENT_CONFLICT") {
			t.Fatalf("verify event exit=%d out=%q, want non-zero with HOST_AGENT_CONFLICT", code, out)
		}
	})

	t.Run("verify reads GpuworksStateDirLocked event", func(t *testing.T) {
		script, err := Verify("gpuworks-system")
		if err != nil {
			t.Fatal(err)
		}
		fake := `
case "$*" in
  "get --raw /version") echo '{"gitVersion":"v1.30.0"}'; exit 0 ;;
  *"get daemonset gpuworks-agent") exit 0 ;;
  *"get daemonset "*) echo "1"; exit 0 ;;
  *"get pods "*) printf 'agent-pod-lock\x1fgpu-node-3\x1f\x1fCrashLoopBackOff\x1f1\x1f\x1f\n'; exit 0 ;;
  *"get events "*reason=GpuworksStateDirLocked*) echo "another gpuworks agent already runs on /opt/gpuworks"; exit 0 ;;
esac
exit 0`
		out, code := runWithFakeKubectl(t, script, fake)
		if code == 0 || !strings.Contains(out, "gpu-node-3") || !strings.Contains(out, "HOST_AGENT_CONFLICT") {
			t.Fatalf("verify locked event exit=%d out=%q, want non-zero with HOST_AGENT_CONFLICT", code, out)
		}
	})

	t.Run("verify falls back to HOST_AGENT_CONFLICT termination log code", func(t *testing.T) {
		script, err := Verify("gpuworks-system")
		if err != nil {
			t.Fatal(err)
		}
		fake := `
case "$*" in
  "get --raw /version") echo '{"gitVersion":"v1.30.0"}'; exit 0 ;;
  *"get daemonset gpuworks-agent") exit 0 ;;
  *"get daemonset "*) echo "1"; exit 0 ;;
  *"get pods "*) printf 'agent-pod-2\x1fgpu-node-2\x1f\x1fCrashLoopBackOff\x1f1\x1f\x1f\n'; exit 0 ;;
  *"get events "*) exit 0 ;;
  *"get pod agent-pod-2"*) printf 'HOST_AGENT_CONFLICT\n/opt/gpuworks/gpuworks-agent.conf exists\n'; exit 0 ;;
esac
exit 0`
		out, code := runWithFakeKubectl(t, script, fake)
		if code == 0 || !strings.Contains(out, "gpu-node-2") || !strings.Contains(out, "HOST_AGENT_CONFLICT") {
			t.Fatalf("verify term_msg exit=%d out=%q, want non-zero with HOST_AGENT_CONFLICT", code, out)
		}
	})
}
