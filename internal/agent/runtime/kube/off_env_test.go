package kube

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// A pod carries the grant's off values for the keys the workload does not
// state, as the docker CLIs do (ADR 0129 decision 8); a key it states keeps
// its value, and the selection is still the granted cards.
func TestAnInstancePodCarriesTheGrantsOffValues(t *testing.T) {
	spec := runtime.WorkloadSpec{
		Name: "gw-1", Image: "img", DockerArgs: []string{"--gpus", `"device=1"`},
		Env:   map[string]string{"NVIDIA_GDS": "enabled"},
		Grant: runtime.DeviceGrant{OffEnv: map[string]string{"NVIDIA_MOFED": "disabled", "NVIDIA_GDS": "disabled"}},
	}
	pod, err := instancePod(spec, podOptions{Namespace: "ns", NodeName: "n", RuntimeClass: "nvidia"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range pod.Spec.Containers[0].Env {
		got[e.Name] = e.Value
	}
	if got["NVIDIA_MOFED"] != "disabled" || got["NVIDIA_GDS"] != "enabled" || got["NVIDIA_VISIBLE_DEVICES"] == "void" {
		t.Fatalf("pod env %v", got)
	}
}
