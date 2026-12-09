package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/proto"
)

// dgpuLimitEnvCorpus reads the key list the server's warning test reads too.
func dgpuLimitEnvCorpus(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "accelerator", "testdata", "dgpu_limit_env_keys.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			keys = append(keys, line)
		}
	}
	return keys
}

// On an NVIDIA slice the agent drops exactly the keys
// accelerator.DGPULimitEnvKey names, which are the keys the server warns
// are ignored (GWKS-898; the server half is
// TestDeploymentRuntimeEnv/a_slice's_own_limit_keys_are_named_as_ignored).
// At a compute limit of 0, which is what every deployment carries today,
// and at one the platform sets.
//
//	go test ./internal/agent/engine/ -run TestADGPUInstanceDropsTheKeysTheServerWarnsAbout
func TestADGPUInstanceDropsTheKeysTheServerWarnsAbout(t *testing.T) {
	keys := dgpuLimitEnvCorpus(t)
	for _, smPct := range []int{0, 50} {
		e := NewWithProber(nil, nil, nil, t.TempDir(), &gpu.FixedProber{VendorName: accelerator.VendorNVIDIA})
		e.extractLibvgpu = func(path string) (string, error) {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return "", err
			}
			return path, os.WriteFile(path, []byte("fake-libvgpu"), 0o755)
		}
		env := map[string]string{}
		for _, k := range keys {
			env[k] = "own-" + k
		}
		ws := runtime.WorkloadSpec{Env: env}
		spec := proto.InstanceDesiredState{UUID: "instance-a", GPUIndexes: []int{0, 1}, VRAMLimitBytes: 4 << 30, SMLimitPct: smPct, PartitionBackend: accelerator.BackendNVIDIALogical}
		if ok, reason := e.applyPartition(context.Background(), &ws, spec); !ok {
			t.Fatal(reason)
		}
		for _, k := range keys {
			dropped := ws.Env[k] != "own-"+k
			if want := accelerator.DGPULimitEnvKey(k, accelerator.DGPUComputeLimited(smPct)); dropped != want {
				t.Errorf("compute %d%%: %s dropped=%v, the shared list says %v", smPct, k, dropped, want)
			}
		}
	}
}
