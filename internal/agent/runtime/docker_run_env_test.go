package runtime

import (
	"maps"
	"testing"
)

// Where the grant names toolkit devices, the docker CLIs pass the toolkit's
// selection variable as void whatever the workload says, so a node whose
// default runtime is the toolkit's cannot add the cards it names (ADR 0129
// decision 8). Without toolkit devices the workload's environment is passed
// as it is, and the workload's own map is never edited.
func TestDockerRunEnvVoidsTheToolkitSelection(t *testing.T) {
	own := map[string]string{"NVIDIA_VISIBLE_DEVICES": "all", "HF_HOME": "/cache"}
	before := maps.Clone(own)

	granted := WorkloadSpec{Env: own, Grant: DeviceGrant{ToolkitDevices: []int{1}}}
	got := granted.DockerRunEnv()
	want := map[string]string{"NVIDIA_VISIBLE_DEVICES": "void", "HF_HOME": "/cache"}
	if !maps.Equal(got, want) {
		t.Fatalf("with toolkit devices: %v, want %v", got, want)
	}
	if !maps.Equal(own, before) {
		t.Fatalf("the workload's own env was edited: %v", own)
	}

	unset := WorkloadSpec{Env: map[string]string{"HF_HOME": "/cache"}, Grant: DeviceGrant{ToolkitDevices: []int{0, 2}}}
	if got := unset.DockerRunEnv()["NVIDIA_VISIBLE_DEVICES"]; got != "void" {
		t.Fatalf("an image's own value is not overridden: %q", got)
	}

	// A toolkit node that granted no cards voids the selection too
	// (GWKS-903).
	ungranted := WorkloadSpec{Env: own, Grant: DeviceGrant{ToolkitNode: true}}
	if got := ungranted.DockerRunEnv(); !maps.Equal(got, want) {
		t.Fatalf("toolkit node without a grant: %v, want %v", got, want)
	}

	for name, grant := range map[string]DeviceGrant{
		"no grant":     {},
		"device nodes": {Devices: []Device{{Path: "/dev/kfd"}}, RuntimeClass: PlainRuntimeClass},
	} {
		spec := WorkloadSpec{Env: own, Grant: grant}
		if got := spec.DockerRunEnv(); !maps.Equal(got, before) {
			t.Fatalf("%s: %v, want the workload's own %v", name, got, before)
		}
	}
}
