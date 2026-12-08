package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A container killed for memory under a memory limit says at which limit
// (ADR 0121 decision 4): the instance's runtime failure and the failure its
// timeline entries carry, on the instance's and the deployment's timeline,
// have memory_limit_bytes from the launch snapshot. A kill without a limit,
// and any other failure, have none.
func TestAKillForMemoryNamesTheLimitItHappenedAt(t *testing.T) {
	h := newEventsHarness(t, "oom_memory_limit")
	exit := 137
	launch := func(uuid string, resources *proto.ContainerResources) {
		t.Helper()
		spec, err := json.Marshal(proto.InstanceDesiredState{ResolvedLaunch: proto.ResolvedLaunch{Resources: resources}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.CreateInstance(&store.Instance{UUID: uuid, DeploymentID: h.instance.DeploymentID, NodeID: h.instance.NodeID, State: proto.InstStarting, DesiredStateJSON: string(spec)}); err != nil {
			t.Fatal(err)
		}
	}
	limit := &proto.ContainerResources{MemoryBytes: 512 << 20, MemorySource: proto.ContainerResourceSourceDeployment}
	launch("killed-at-limit", limit)
	launch("killed-unlimited", nil)
	launch("exited-at-limit", limit)
	for uuid, failure := range map[string]proto.RuntimeFailure{
		"killed-at-limit":  {Code: proto.ErrorContainerOOMKilled, OOMKilled: true, ExitCode: &exit, Phase: proto.PhaseServing},
		"killed-unlimited": {Code: proto.ErrorContainerOOMKilled, OOMKilled: true, ExitCode: &exit, Phase: proto.PhaseServing},
		"exited-at-limit":  {Code: proto.ErrorContainerExited, ExitCode: &exit, Phase: proto.PhaseServing},
	} {
		if err := h.store.SetInstanceFailed(uuid, failure, "container stopped"); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]any{"killed-at-limit": float64(512 << 20), "killed-unlimited": nil, "exited-at-limit": nil}

	for uuid, limit := range want {
		rec := h.get(t, "/api/v1/instances/"+uuid)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET instance %s: %d %s", uuid, rec.Code, rec.Body.String())
		}
		var body struct {
			RuntimeFailure struct {
				Code   string         `json:"code"`
				Params map[string]any `json:"params"`
			} `json:"runtime_failure"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if got := body.RuntimeFailure.Params["memory_limit_bytes"]; got != limit {
			t.Errorf("instance %s runtime_failure memory_limit_bytes = %v, want %v", uuid, got, limit)
		}
		failed := 0
		for _, ev := range h.events(t, "/api/v1/instances/"+uuid+"/events") {
			failure, ok := ev.Params["failure"].(map[string]any)
			if !ok {
				continue
			}
			failed++
			params, _ := failure["params"].(map[string]any)
			if got := params["memory_limit_bytes"]; got != limit {
				t.Errorf("instance %s timeline failure memory_limit_bytes = %v, want %v", uuid, got, limit)
			}
		}
		if failed == 0 {
			t.Fatalf("instance %s timeline has no failure entry", uuid)
		}
	}

	// The deployment's timeline reads the limits of its instances in one
	// read and words each failure with its own instance's limit.
	seen := map[string]bool{}
	for _, ev := range h.events(t, fmt.Sprintf("/api/v1/deployments/%d/events", h.instance.DeploymentID)) {
		failure, ok := ev.Params["failure"].(map[string]any)
		if !ok {
			continue
		}
		params, _ := failure["params"].(map[string]any)
		code, _ := failure["code"].(string)
		limited := params["memory_limit_bytes"] != nil
		seen[fmt.Sprintf("%s/%v", code, limited)] = true
	}
	for _, key := range []string{"CONTAINER_OOM_KILLED/true", "CONTAINER_OOM_KILLED/false", "CONTAINER_EXITED/false"} {
		if !seen[key] {
			t.Errorf("deployment timeline has no %s failure; saw %v", key, seen)
		}
	}
	if seen["CONTAINER_EXITED/true"] {
		t.Error("a failure that is not a kill for memory names a memory limit")
	}
}

// The scheduling history words a failed attempt's kill for memory with the
// limit the killed container ran under, read from that attempt's launch
// snapshot; an attempt that failed for another reason under the same limit
// names none. The params of each entry, exactly as on the wire.
func TestSchedulingHistoryNamesTheLimitAnAttemptWasKilledAt(t *testing.T) {
	rig := newScheduleRig(t)
	spec, err := json.Marshal(proto.InstanceDesiredState{ResolvedLaunch: proto.ResolvedLaunch{
		Resources: &proto.ContainerResources{MemoryBytes: 512 << 20, MemorySource: proto.ContainerResourceSourceDeployment}}})
	if err != nil {
		t.Fatal(err)
	}
	exit := 137
	for _, attempt := range []struct {
		uuid    string
		failure proto.RuntimeFailure
	}{
		{"killed-at-limit", proto.RuntimeFailure{Code: proto.ErrorContainerOOMKilled, OOMKilled: true, ExitCode: &exit, Phase: proto.PhaseServing}},
		{"exited-at-limit", proto.RuntimeFailure{Code: proto.ErrorContainerExited, ExitCode: &exit, Phase: proto.PhaseServing}},
	} {
		inst := &store.Instance{UUID: attempt.uuid, DeploymentID: rig.multi.ID, State: proto.InstFailed, DesiredStateJSON: string(spec)}
		if _, err := rig.st.CreateInstance(inst); err != nil {
			t.Fatal(err)
		}
		failure := attempt.failure
		rig.st.AddInstanceEventCode(inst, store.EventKindLifecycle, store.EventReplicaRebuilt,
			store.WithEventFailure(map[string]any{"replica": 1, "attempt": 2, "reason": "container stopped", "node": "gpu-1"}, &failure))
	}

	status, items, body := rig.history(t, rig.session, "")
	if status != http.StatusOK || historyCodesOf(items) != "REPLICA_REBUILT,REPLICA_REBUILT" {
		t.Fatalf("history = %d %s", status, body)
	}
	want := map[string]string{
		"exited-at-limit": `{"attempt":2,"failure":{"code":"CONTAINER_EXITED","message":"container stopped","params":{"arch":"","detail":"","exit_code":137,"feature":"","node":"","os":"","phase":"serving","required_arch":"","required_os":"","required_runtime":"","resource":"","runtime":"","vendor":""}},"node":"gpu-1","reason":"container stopped","replica":1}`,
		"killed-at-limit": `{"attempt":2,"failure":{"code":"CONTAINER_OOM_KILLED","message":"container stopped","params":{"arch":"","detail":"","exit_code":137,"feature":"","memory_limit_bytes":536870912,"node":"","oom_killed":true,"os":"","phase":"serving","required_arch":"","required_os":"","required_runtime":"","resource":"","runtime":"","vendor":""}},"node":"gpu-1","reason":"container stopped","replica":1}`,
	}
	for _, item := range items {
		uuid, _ := item["instance"].(string)
		got, err := json.Marshal(item["params"])
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want[uuid] {
			t.Errorf("attempt %s params\n got %s\nwant %s", uuid, got, want[uuid])
		}
	}
}
