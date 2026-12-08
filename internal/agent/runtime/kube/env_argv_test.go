package kube

import (
	"encoding/json"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
)

// A pod carries the environment as structured env entries, sent to the API
// server as JSON: each value, whatever it holds, is one entry's value there.
func TestInstancePodKeepsEachEnvironmentValueWhole(t *testing.T) {
	awkward := map[string]string{
		"A": "x y", "B": `it's "q"`, "C": "$HOME `id` $(id)", "D": "line1\nline2",
		"E": "a=b=c", "F": "中文 值", "G": "",
	}
	pod, err := instancePod(runtime.WorkloadSpec{Name: "gpuworks-x", Image: "img", Env: awkward}, podOptions{Namespace: "gw", NodeName: "n1"})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	var sent kubeapi.Pod
	if err := json.Unmarshal(wire, &sent); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, entry := range sent.Spec.Containers[0].Env {
		got[entry.Name] = entry.Value
	}
	for key, want := range awkward {
		if value, ok := got[key]; !ok || value != want {
			t.Errorf("env %s = %q (present %v), want %q", key, value, ok, want)
		}
	}
}

// docker run -e takes its value verbatim: quotes in it are part of the value,
// so the pod's env keeps them, where --gpus' own quoting is still undone.
func TestTranslateDockerArgsKeepsEnvValuesVerbatim(t *testing.T) {
	tr, err := translateDockerArgs([]string{"-e", `C="quoted"`, "--env=D='single'", "-e", `E=it's`, "--gpus", `"device=1"`})
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"C": `"quoted"`, "D": "'single'", "E": "it's", "NVIDIA_VISIBLE_DEVICES": "1"} {
		if tr.Env[key] != want {
			t.Errorf("env %s = %q, want %q", key, tr.Env[key], want)
		}
	}
}
