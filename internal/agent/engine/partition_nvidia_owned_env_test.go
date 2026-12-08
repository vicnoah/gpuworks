package engine

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/proto"
)

// The limits a dGPU instance runs under are the platform's. HAMi-core reads
// a per-card key before the global one (CUDA_DEVICE_SM_LIMIT_<i>,
// CUDA_DEVICE_MEMORY_LIMIT_<i>), turns the compute limiter off for
// GPU_CORE_UTILIZATION_POLICY=DISABLE, and takes its shared region from
// CUDA_DEVICE_MEMORY_SHARED_CACHE, and resolves the CUDA driver calls from
// the library CUDA_REDIRECT names, so a deployment stating any of them
// could lift what the platform set. Those keys are dropped from the
// workload's environment; what the platform did not limit (here compute,
// at 0 or 100 per cent) is the workload's own business (GWKS-889).
//
//	go test ./internal/agent/engine/ -run TestADGPUInstanceRunsUnderThePlatformsLimitsOnly
func TestADGPUInstanceRunsUnderThePlatformsLimitsOnly(t *testing.T) {
	own := map[string]string{
		"CUDA_DEVICE_SM_LIMIT":            "100",
		"CUDA_DEVICE_SM_LIMIT_0":          "100",
		"CUDA_DEVICE_SM_LIMIT_7":          "100",
		"GPU_CORE_UTILIZATION_POLICY":     "disable",
		"CUDA_DEVICE_MEMORY_LIMIT":        "0",
		"CUDA_DEVICE_MEMORY_LIMIT_1":      "80g",
		"CUDA_DEVICE_MEMORY_LIMIT_5":      "80g",
		"CUDA_DEVICE_MEMORY_SHARED_CACHE": "/tmp/own.cache",
		"CUDA_REDIRECT":                   "/usr/lib/x86_64-linux-gnu/libcuda.so.1",
		"OTHER":                           "kept",
	}
	partitioned := func(t *testing.T, smPct int) map[string]string {
		t.Helper()
		state := t.TempDir()
		e := NewWithProber(nil, nil, nil, state, &gpu.FixedProber{VendorName: accelerator.VendorNVIDIA})
		e.extractLibvgpu = func(path string) (string, error) {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return "", err
			}
			return path, os.WriteFile(path, []byte("fake-libvgpu"), 0o755)
		}
		env := map[string]string{}
		for k, v := range own {
			env[k] = v
		}
		ws := runtime.WorkloadSpec{Env: env}
		spec := proto.InstanceDesiredState{UUID: "instance-a", GPUIndexes: []int{0, 1}, VRAMLimitBytes: 4 << 30, SMLimitPct: smPct, PartitionBackend: accelerator.BackendNVIDIALogical}
		if ok, reason := e.applyPartition(context.Background(), &ws, spec); !ok {
			t.Fatal(reason)
		}
		return ws.Env
	}
	memory := strconv.FormatInt(4<<30, 10)

	env := partitioned(t, 50)
	want := map[string]string{
		"LD_PRELOAD":                      "/gpuworks/libvgpu.so",
		"CUDA_DEVICE_MEMORY_SHARED_CACHE": "/gpuworks/cache/instance-a.cache",
		"CUDA_DEVICE_MEMORY_LIMIT_0":      memory,
		"CUDA_DEVICE_MEMORY_LIMIT_1":      memory,
		"CUDA_DEVICE_SM_LIMIT":            "50",
		"OTHER":                           "kept",
	}
	if len(env) != len(want) {
		t.Fatalf("with a compute limit: env = %v, want %v", env, want)
	}
	for k, v := range want {
		if env[k] != v {
			t.Fatalf("with a compute limit: %s = %q, want %q (env %v)", k, env[k], v, env)
		}
	}

	// Without a compute limit the platform sets none, and the workload's
	// own compute keys only limit itself; its memory keys still go.
	env = partitioned(t, 0)
	for _, k := range []string{"CUDA_DEVICE_SM_LIMIT", "CUDA_DEVICE_SM_LIMIT_0", "CUDA_DEVICE_SM_LIMIT_7", "GPU_CORE_UTILIZATION_POLICY"} {
		if env[k] != own[k] {
			t.Fatalf("without a compute limit: %s = %q, want the workload's %q", k, env[k], own[k])
		}
	}
	for _, k := range []string{"CUDA_DEVICE_MEMORY_LIMIT", "CUDA_DEVICE_MEMORY_LIMIT_5", "CUDA_REDIRECT"} {
		if v, ok := env[k]; ok {
			t.Fatalf("without a compute limit: the workload's %s=%s is kept", k, v)
		}
	}
	if env["CUDA_DEVICE_MEMORY_LIMIT_1"] != memory || env["CUDA_DEVICE_MEMORY_SHARED_CACHE"] != "/gpuworks/cache/instance-a.cache" {
		t.Fatalf("without a compute limit: env = %v", env)
	}
}
