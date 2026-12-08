package api

import (
	"encoding/json"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// An instance shows the limits it runs with, from its launch snapshot, on
// the detail and in its deployment's list, as literal wire JSON. Only the
// detail says what the next container would start with, and only when that
// differs in value: a raised deployment limit, a site default that now
// applies, or a limit removed (next_unlimited). The same values from another
// layer change nothing the container gets and are not shown.
func TestInstanceShowsItsLimitsAndTheNextStartsAsWireJSON(t *testing.T) {
	h := newEventsHarness(t, "instance_next_resources")
	spec, err := json.Marshal(proto.InstanceDesiredState{UUID: "limited", ResolvedLaunch: proto.ResolvedLaunch{
		Resources: &proto.ContainerResources{MemoryBytes: 8 << 30, CPUSource: proto.ContainerResourceSourceNone, MemorySource: proto.ContainerResourceSourceDeployment},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.CreateInstance(&store.Instance{UUID: "limited", DeploymentID: h.instance.DeploymentID, NodeID: h.instance.NodeID, State: proto.InstRunning, GPUIndexes: "[0,1]", DesiredStateJSON: string(spec)}); err != nil {
		t.Fatal(err)
	}
	setDeployment := func(cpu, memory int64) {
		t.Helper()
		if err := h.store.DB().Model(&store.Deployment{}).Where("id = ?", h.instance.DeploymentID).Updates(map[string]any{"cpu_limit_millis": cpu, "memory_limit_bytes": memory}).Error; err != nil {
			t.Fatal(err)
		}
	}
	detail := func() map[string]json.RawMessage {
		t.Helper()
		rec := h.get(t, "/api/v1/instances/limited")
		if rec.Code != 200 {
			t.Fatalf("GET instance: %d %s", rec.Code, rec.Body.String())
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	expect := func(step string, body map[string]json.RawMessage, want map[string]string) {
		t.Helper()
		for key, value := range want {
			if got := string(body[key]); got != value {
				t.Errorf("%s: %s = %s, want %s", step, key, got, value)
			}
		}
	}
	current := `{"cpu_millis":0,"memory_bytes":8589934592,"cpu_source":"none","memory_source":"deployment"}`

	setDeployment(0, 8<<30)
	expect("unchanged", detail(), map[string]string{"resources": current, "next_resources": "", "next_unlimited": ""})

	setDeployment(0, 16<<30)
	expect("raised", detail(), map[string]string{"resources": current,
		"next_resources": `{"cpu_millis":0,"memory_bytes":17179869184,"cpu_source":"none","memory_source":"deployment"}`, "next_unlimited": ""})

	// The same 8 GiB, now from the site default for two cards.
	setDeployment(0, 0)
	if err := h.store.SetContainerResourcePolicy(store.ContainerResourcePolicy{MemoryPerCardBytes: 4 << 30}); err != nil {
		t.Fatal(err)
	}
	expect("same values from another layer", detail(), map[string]string{"next_resources": "", "next_unlimited": ""})

	if err := h.store.SetContainerResourcePolicy(store.ContainerResourcePolicy{CPUPerCardMillis: 2000, MemoryPerCardBytes: 4 << 30}); err != nil {
		t.Fatal(err)
	}
	expect("site default for two cards", detail(), map[string]string{
		"next_resources": `{"cpu_millis":4000,"memory_bytes":8589934592,"cpu_source":"site_default","memory_source":"site_default"}`})

	setDeployment(-1, -1)
	expect("removed", detail(), map[string]string{"resources": current, "next_resources": "", "next_unlimited": "true"})

	// The list shows what each instance runs with and nothing about the next.
	list := h.get(t, "/api/v1/instances")
	var items struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	_ = json.Unmarshal(list.Body.Bytes(), &items)
	for _, item := range items.Items {
		if string(item["uuid"]) == `"limited"` {
			expect("list", item, map[string]string{"resources": current, "next_resources": "", "next_unlimited": ""})
		}
	}
}
