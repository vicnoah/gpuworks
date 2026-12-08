package api

import (
	"encoding/json"
	"fmt"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// The evaluate form refuses a manual multi-node replica whose ranks span
// GPU vendors, on the node list (GWKS-590, ADR 0057 2026-12-02 revision).
func TestEvaluateRefusesAMultiNodeReplicaAcrossVendors(t *testing.T) {
	evaluate, modelID, st := newParallelEvaluateWith(t, nil)
	status := nodeStatusTwoGPUs("par-b", 1)
	status.Sys.GPUVendor, status.Sys.Framework, status.Sys.FrameworkVersion = "ascend", "cann", "8.0"
	for i := range status.GPUs {
		status.GPUs[i] = proto.GPUInfo{Index: i, Name: "Ascend910B4", Vendor: "ascend", ArchID: "910B4", MemoryTotalBytes: 64 << 30, Healthy: true}
	}
	if err := st.UpdateNodeStatus("par-b", status); err != nil {
		t.Fatal(err)
	}
	out := evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"],"placement":{"tp":2}}`, modelID))
	if out.OK || len(out.Errors) != 1 || out.Errors[0].Field != "node_uuids" || out.Errors[0].Code != messages.ErrorDistributedVendorMismatch {
		t.Fatalf("cross-vendor evaluate = ok %v errors %+v", out.OK, out.Errors)
	}
	if p := out.Errors[0].Params; p["rank"] != float64(1) || p["node"] != "par-b" || p["vendor"] != "ascend" || p["expected_vendor"] != "nvidia" {
		t.Fatalf("params = %v", p)
	}
	// With TP and PP left blank the platform recommends them; the node list
	// is refused the same way before any rank is tried.
	out = evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"]}`, modelID))
	if out.OK || len(out.Errors) != 1 || out.Errors[0].Field != "node_uuids" || out.Errors[0].Code != messages.ErrorDistributedVendorMismatch {
		t.Fatalf("cross-vendor evaluate with a recommended layout = ok %v errors %+v", out.OK, out.Errors)
	}
}

// Mixed architectures of one vendor stay deployable: the evaluation is ok
// and carries the DISTRIBUTED_ARCH_MIXED warning naming the rank. This is
// the H20 with RTX 3090 pair of GWKS-590.
func TestEvaluateWarnsAboutAMultiNodeReplicaAcrossArchitectures(t *testing.T) {
	evaluate, modelID, st := newParallelEvaluateWith(t, nil)
	status := nodeStatusTwoGPUs("par-b", 1)
	for i := range status.GPUs {
		status.GPUs[i] = proto.GPUInfo{Index: i, Name: "NVIDIA GeForce RTX 3090", Vendor: "nvidia", ArchID: "sm_86", ComputeCapability: "8.6", MemoryTotalBytes: 80 << 30, Healthy: true}
	}
	if err := st.UpdateNodeStatus("par-b", status); err != nil {
		t.Fatal(err)
	}
	out := evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"],"placement":{"tp":2}}`, modelID))
	if !out.OK || len(out.Errors) != 0 {
		t.Fatalf("mixed-architecture evaluate = ok %v errors %+v", out.OK, out.Errors)
	}
	var warnings []messages.Warning
	if err := json.Unmarshal(out.Warnings, &warnings); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, w := range warnings {
		if w.Code != messages.WarningDistributedArchMixed {
			continue
		}
		found++
		if w.Params["rank"] != float64(1) || w.Params["node"] != "par-b" || w.Params["arch"] != "ampere" || w.Params["expected_arch"] != "hopper" {
			t.Fatalf("warning params = %v", w.Params)
		}
	}
	if found != 1 {
		t.Fatalf("warnings = %s, want one %s", out.Warnings, messages.WarningDistributedArchMixed)
	}
	// One architecture: no warning.
	same := nodeStatusTwoGPUs("par-b", 1)
	if err := st.UpdateNodeStatus("par-b", same); err != nil {
		t.Fatal(err)
	}
	out = evaluate(fmt.Sprintf(`{"model_id":%d,"engine":"vllm","nnodes":2,"node_uuids":["par-a","par-b"],"placement":{"tp":2}}`, modelID))
	if string(out.Warnings) != "" && json.Unmarshal(out.Warnings, &warnings) == nil {
		for _, w := range warnings {
			if w.Code == messages.WarningDistributedArchMixed {
				t.Fatalf("one architecture warned: %s", out.Warnings)
			}
		}
	}
}
