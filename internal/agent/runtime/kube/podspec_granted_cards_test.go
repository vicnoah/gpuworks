package kube

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// The cards a pod sees are the ones its grant names (--gpus): a value the
// workload's own environment states for NVIDIA_VISIBLE_DEVICES does not
// widen them, whatever it names (every card, other indexes, a card by UUID,
// a CDI device). This is what docker does with the same workload: the
// daemon appends the --gpus selection after the container's own variables,
// and the last one is read. A value that selects no card ("void", "none")
// only narrows what the pod gets, so the workload keeps it (GWKS-846).
//
//	go test ./internal/agent/runtime/kube/ -run TestAPodSeesOnlyTheCardsItsGrantNames
func TestAPodSeesOnlyTheCardsItsGrantNames(t *testing.T) {
	named := func(v string) (nvidiaVisibility, error) {
		return nvidiaVisibility{Devices: "k8s.device-plugin.nvidia.com/gpu=" + operatorCards[1]}, nil
	}
	for _, tc := range []struct {
		name    string
		resolve func(string) (nvidiaVisibility, error)
		want    string
	}{
		{"the node names cards as given", nil, "1"},
		{"the node resolves card names", named, "k8s.device-plugin.nvidia.com/gpu=" + operatorCards[1]},
	} {
		for _, own := range []string{"all", "0,1,2,3", "GPU-" + "11111111-2222-3333-4444-555555555555", "nvidia.com/gpu=all", " all ", "ALL"} {
			spec := runtime.WorkloadSpec{Name: "gw-1", Image: "img", DockerArgs: []string{"--gpus", `"device=1"`},
				Env: map[string]string{"NVIDIA_VISIBLE_DEVICES": own, "OTHER": "kept"}}
			env := podEnv(t, spec, podOptions{Namespace: "ns", NodeName: "n", RuntimeClass: "nvidia", NVIDIAVisible: tc.resolve})
			if env["NVIDIA_VISIBLE_DEVICES"] != tc.want || env["OTHER"] != "kept" {
				t.Fatalf("%s, own %q: env = %v, want NVIDIA_VISIBLE_DEVICES=%s", tc.name, own, env, tc.want)
			}
		}
		for _, own := range []string{"void", "none"} {
			spec := runtime.WorkloadSpec{Name: "gw-1", Image: "img", DockerArgs: []string{"--gpus", `"device=1"`},
				Env: map[string]string{"NVIDIA_VISIBLE_DEVICES": own}}
			if env := podEnv(t, spec, podOptions{Namespace: "ns", NodeName: "n", RuntimeClass: "nvidia", NVIDIAVisible: tc.resolve}); env["NVIDIA_VISIBLE_DEVICES"] != own {
				t.Fatalf("%s, own %q selects no card: env = %v", tc.name, own, env)
			}
		}
		// The same variable given as a docker -e option, after --gpus, does
		// not widen the cards either.
		spec := runtime.WorkloadSpec{Name: "gw-1", Image: "img", DockerArgs: []string{"--gpus", `"device=1"`, "-e", "NVIDIA_VISIBLE_DEVICES=all"}}
		if env := podEnv(t, spec, podOptions{Namespace: "ns", NodeName: "n", RuntimeClass: "nvidia", NVIDIAVisible: tc.resolve}); env["NVIDIA_VISIBLE_DEVICES"] != tc.want {
			t.Fatalf("%s, -e after --gpus: env = %v, want NVIDIA_VISIBLE_DEVICES=%s", tc.name, env, tc.want)
		}
	}
	// Without a grant the pod asks for no NVIDIA card and the workload's own
	// value is passed as it is: no NVIDIA runtime class reads it.
	spec := runtime.WorkloadSpec{Name: "gw-1", Image: "img", Env: map[string]string{"NVIDIA_VISIBLE_DEVICES": "all"}}
	pod, err := instancePod(spec, podOptions{Namespace: "ns", NodeName: "n", RuntimeClass: "nvidia"})
	if err != nil {
		t.Fatal(err)
	}
	if pod.Spec.RuntimeClassName != nil {
		t.Fatalf("a pod without a grant runs under %s", *pod.Spec.RuntimeClassName)
	}
}
