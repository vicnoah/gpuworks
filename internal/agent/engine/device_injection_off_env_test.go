package engine

import (
	"log/slog"
	"maps"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// The off values of the vendor's device switches and platform-owned keys
// travel in the grant, which the driver renders, and never in the
// workload's environment: the workload's env stays what the server
// planned, so a launch does not drift from its desired state (ADR 0129
// decision 8). A key the workload states keeps its value.
func TestAGrantedLaunchCarriesTheOffValuesInTheGrant(t *testing.T) {
	nvidiaOff := map[string]string{"NVIDIA_GDS": "disabled", "NVIDIA_MOFED": "disabled", "NVIDIA_NVSWITCH": "disabled", "NVIDIA_GDRCOPY": "disabled", "NVIDIA_IMEX_CHANNELS": "void"}
	ascendOff := map[string]string{"ASCEND_VNPU_SPECS": "", "ASCEND_RUNTIME_OPTIONS": ""}
	for _, tc := range []struct {
		name   string
		prober gpu.Prober
		driver string
		off    map[string]string
	}{
		{"nvidia-docker", &gpu.SMIProber{}, "docker", nvidiaOff},
		{"nvidia-nerdctl", &gpu.SMIProber{}, "nerdctl", nvidiaOff},
		{"ascend-docker", &gpu.AscendProber{}, "docker", ascendOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := NewWithProber(&headlessTestDriver{name: tc.driver}, nil, slog.Default(), t.TempDir(), tc.prober)
			own := map[string]string{"USER_SETTING": "kept", "NVIDIA_MOFED": "enabled", "ASCEND_RUNTIME_OPTIONS": "NODRV"}
			ws := runtime.WorkloadSpec{Env: maps.Clone(own)}
			if err := e.applyDeviceInjectionForLaunch(t.Context(), &ws, []int{3, 7}, runtime.TargetNamed(tc.driver), 1); err != nil {
				t.Fatal(err)
			}
			for key := range tc.off {
				if value, ok := ws.Env[key]; ok && value != own[key] {
					t.Fatalf("workload env %s=%q: the off value was written into the workload", key, value)
				}
			}
			if !maps.Equal(ws.Grant.OffEnv, tc.off) {
				t.Fatalf("grant off values %v, want %v", ws.Grant.OffEnv, tc.off)
			}
			rendered := ws.DockerRunEnv()
			for key, value := range tc.off {
				want := value
				if stated, ok := own[key]; ok {
					want = stated
				}
				if rendered[key] != want {
					t.Fatalf("rendered %s=%q, want %q", key, rendered[key], want)
				}
			}
		})
	}
}
