package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

// An agent that can enforce container limits says so with the capability; one
// that cannot says why under resource_limits_unavailable, a code. A hello
// that has neither (an older agent) leaves the key out.
func TestHelloResourceLimitsWireJSON(t *testing.T) {
	raw, err := json.Marshal(Hello{ProtoMin: 1, ProtoMax: 2, Version: "v1", Caps: []string{CapLaunchResourceLimits}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"proto_min":1,"proto_max":2,"version":"v1","caps":["launch.resource_limits"]}`; string(raw) != want {
		t.Fatalf("wire = %s, want %s", raw, want)
	}
	raw, err = json.Marshal(Hello{ProtoMin: 1, ProtoMax: 2, Version: "v1", ResourceLimitsUnavailable: ErrorResourceLimitsCgroupUnavailable})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"proto_min":1,"proto_max":2,"version":"v1","resource_limits_unavailable":"RESOURCE_LIMITS_CGROUP_UNAVAILABLE"}`
	if string(raw) != want {
		t.Fatalf("wire = %s, want %s", raw, want)
	}
	var got Hello
	if err := json.Unmarshal([]byte(want), &got); err != nil || got.ResourceLimitsUnavailable != ErrorResourceLimitsCgroupUnavailable {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	raw, _ = json.Marshal(Hello{ProtoMin: 1, ProtoMax: 2, Version: "v1"})
	if strings.Contains(string(raw), "resource_limits") {
		t.Fatalf("an agent that says nothing wrote %s", raw)
	}
	if ErrorResourceLimitsRuntimeUnsupported != "RESOURCE_LIMITS_RUNTIME_UNSUPPORTED" {
		t.Fatalf("runtime code = %s", ErrorResourceLimitsRuntimeUnsupported)
	}
}
