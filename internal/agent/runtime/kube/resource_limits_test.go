package kube

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// A workload's limits become the container's resources.limits; its requests
// stay the platform's 500m / 1Gi but never above a limit, which the API
// server would refuse. Device plugin resources stay in both.
func TestInstancePodRendersResourceLimits(t *testing.T) {
	for _, tc := range []struct {
		name       string
		limits     runtime.ResourceLimits
		wantLimits map[string]string
		wantCPU    string
		wantMemory string
	}{
		{"none", runtime.ResourceLimits{}, nil, "500m", "1Gi"},
		{"above the requests", runtime.ResourceLimits{CPUMillis: 2500, MemoryBytes: 64 << 30}, map[string]string{"cpu": "2500m", "memory": "68719476736"}, "500m", "1Gi"},
		{"below the requests", runtime.ResourceLimits{CPUMillis: 200, MemoryBytes: 512 << 20}, map[string]string{"cpu": "200m", "memory": "536870912"}, "200m", "536870912"},
		{"memory only", runtime.ResourceLimits{MemoryBytes: 8 << 30}, map[string]string{"memory": "8589934592"}, "500m", "1Gi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod, err := instancePod(runtime.WorkloadSpec{Name: "w", Image: "fake", Resources: tc.limits}, podOptions{Namespace: "gw", NodeName: "n1"})
			if err != nil {
				t.Fatal(err)
			}
			r := pod.Spec.Containers[0].Resources
			if len(r.Limits) != len(tc.wantLimits) {
				t.Fatalf("limits = %v, want %v", r.Limits, tc.wantLimits)
			}
			for k, v := range tc.wantLimits {
				if r.Limits[k] != v {
					t.Fatalf("limits = %v, want %v", r.Limits, tc.wantLimits)
				}
			}
			if r.Requests["cpu"] != tc.wantCPU || r.Requests["memory"] != tc.wantMemory {
				t.Fatalf("requests = %v, want cpu %s memory %s", r.Requests, tc.wantCPU, tc.wantMemory)
			}
		})
	}
	reqs := map[string]string{"gpuworks.ai/accelerator-0": "1"}
	spec := runtime.WorkloadSpec{Name: "w", Image: "fake", DockerArgs: []string{"--device", "/dev/accel0"}, Resources: runtime.ResourceLimits{MemoryBytes: 8 << 30}}
	pod, err := instancePod(spec, podOptions{Namespace: "gw", NodeName: "n1", DeviceRequests: reqs})
	if err != nil {
		t.Fatal(err)
	}
	if r := pod.Spec.Containers[0].Resources; r.Limits["gpuworks.ai/accelerator-0"] != "1" || r.Limits["memory"] != "8589934592" || r.Requests["gpuworks.ai/accelerator-0"] != "1" {
		t.Fatalf("device and memory limits together = %+v", r)
	}
}
