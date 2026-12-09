package runtime

import (
	"maps"
	"testing"
)

// GrantedEnv writes the grant's off values for the keys the workload does
// not state; a key it states keeps its value, an empty one included (ADR
// 0129 decision 8). The workload's own map is never edited, and without off
// values it is returned as it is.
func TestGrantedEnvWritesOffValuesTheWorkloadDoesNotState(t *testing.T) {
	own := map[string]string{"NVIDIA_MOFED": "enabled", "NVIDIA_IMEX_CHANNELS": "", "HF_HOME": "/cache"}
	before := maps.Clone(own)
	spec := WorkloadSpec{Env: own, Grant: DeviceGrant{OffEnv: map[string]string{"NVIDIA_MOFED": "disabled", "NVIDIA_GDS": "disabled", "NVIDIA_IMEX_CHANNELS": "void"}}}
	want := map[string]string{"NVIDIA_MOFED": "enabled", "NVIDIA_IMEX_CHANNELS": "", "NVIDIA_GDS": "disabled", "HF_HOME": "/cache"}
	if got := spec.GrantedEnv(); !maps.Equal(got, want) {
		t.Fatalf("granted env %v, want %v", got, want)
	}
	if !maps.Equal(own, before) {
		t.Fatalf("the workload's own env was edited: %v", own)
	}
	if got := (WorkloadSpec{Env: own}).GrantedEnv(); !maps.Equal(got, own) {
		t.Fatalf("without off values: %v", got)
	}
	clone := spec.Grant.Clone()
	clone.OffEnv["NVIDIA_GDS"] = "enabled"
	if spec.Grant.OffEnv["NVIDIA_GDS"] != "disabled" {
		t.Fatal("a cloned grant shares its off values")
	}
}
