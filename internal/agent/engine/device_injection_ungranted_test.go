package engine

import (
	"log/slog"
	"maps"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// A launch granted no cards on an NVIDIA node, under docker or nerdctl,
// still voids the toolkit's selection and writes the off values of the
// device switches it does not state, so that a node whose default runtime
// is the toolkit's does not hand it every card its image names (GWKS-903).
// A pod is left as it is: its cards are named in the selection itself. So
// is udocker, which binds device nodes itself, and every other vendor.
func TestAnUngrantedLaunchVoidsTheToolkitSelection(t *testing.T) {
	own := map[string]string{"NVIDIA_VISIBLE_DEVICES": "all", "NVIDIA_GDS": "enabled", "HF_HOME": "/cache"}
	launch := func(t *testing.T, prober gpu.Prober, driver string) runtime.WorkloadSpec {
		t.Helper()
		e := NewWithProber(&headlessTestDriver{name: driver}, nil, slog.Default(), t.TempDir(), prober)
		ws := runtime.WorkloadSpec{Env: maps.Clone(own), DockerArgs: []string{"--ipc=host"}}
		if err := e.applyDeviceInjectionForLaunch(t.Context(), &ws, nil, runtime.TargetNamed(driver), 1); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	for _, driver := range []string{"docker", "nerdctl"} {
		ws := launch(t, &gpu.SMIProber{}, driver)
		want := map[string]string{"NVIDIA_VISIBLE_DEVICES": "void", "NVIDIA_GDS": "enabled", "HF_HOME": "/cache",
			"NVIDIA_MOFED": "disabled", "NVIDIA_NVSWITCH": "disabled", "NVIDIA_GDRCOPY": "disabled", "NVIDIA_IMEX_CHANNELS": "void"}
		if got := ws.DockerRunEnv(); !maps.Equal(got, want) {
			t.Fatalf("NVIDIA on %s: env %v\nwant %v", driver, got, want)
		}
		if args := ws.DockerRunArgs(); len(args) != 1 || args[0] != "--ipc=host" {
			t.Fatalf("NVIDIA on %s: run args %v, want no card requested", driver, args)
		}
	}
	for _, tc := range []struct {
		name   string
		prober gpu.Prober
		driver string
	}{
		{"NVIDIA on kube", &gpu.SMIProber{}, "kube"},
		{"NVIDIA on udocker", &gpu.SMIProber{}, "udocker"},
		{"Ascend on docker", &gpu.AscendProber{}, "docker"},
	} {
		ws := launch(t, tc.prober, tc.driver)
		if !maps.Equal(ws.Env, own) || ws.Grant.ToolkitNode || !maps.Equal(ws.DockerRunEnv(), own) {
			t.Fatalf("%s: env %v, grant %+v; want the workload's own", tc.name, ws.Env, ws.Grant)
		}
	}
}
