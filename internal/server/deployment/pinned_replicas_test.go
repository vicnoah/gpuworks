package deployment

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/placement"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// The pinned-card replica limit is judged on the node the cards are on: an
// Apple node shares its card by memory (accelerator.SharedByMemory), so two
// replicas pinned to its one card fit and are not refused - at create and
// evaluation, on scaling and on edit - while the same request on a
// whole-card node is.
func TestPinnedReplicaLimitSkipsCardsSharedByMemory(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "pinned_replicas_shared_by_memory"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	register := func(uuid string, gpu proto.GPUInfo, framework string) {
		t.Helper()
		if _, err := st.RegisterNode(uuid, store.HashToken(uuid), uuid); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateNodeStatus(uuid, proto.NodeStatus{
			Sys:  proto.SysInfo{Hostname: uuid, Arch: "arm64", GPUVendor: gpu.Vendor, Framework: framework},
			GPUs: []proto.GPUInfo{gpu},
		}); err != nil {
			t.Fatal(err)
		}
	}
	register("mac", proto.GPUInfo{Index: 0, Name: "Apple M4 Max", Vendor: "apple", ArchID: "M4 Max", MemoryTotalBytes: 96 << 30, Healthy: true}, "metal")
	register("a100", proto.GPUInfo{Index: 0, Name: "NVIDIA A100-SXM4-80GB", Vendor: "nvidia", ArchID: "sm_80", ComputeCapability: "8.0", MemoryTotalBytes: 80 << 30, Healthy: true}, "cuda")
	s := New(Deps{Store: st})
	request := func(node string) *dto.DeployRequest {
		return &dto.DeployRequest{NodeUUID: node, Replicas: 2, Placement: &placement.Document{GPUs: []int{0}, TP: degree(1)}}
	}
	if node, _ := st.NodeWithGPUs("mac"); node == nil || len(node.GPUs) != 1 || node.VendorOf(node.GPUs[0]) != "apple" {
		t.Fatalf("the Apple fixture does not read as an Apple card: %+v", node)
	}
	if err := s.RequestPinnedReplicas(request("mac")); err != nil {
		t.Fatalf("two replicas on an Apple card were refused: %v", err)
	}
	if err := s.RequestPinnedReplicas(request("a100")); !containsProductCode(err, messages.ErrorPinnedGPUsTooFew) {
		t.Fatalf("two replicas on one whole card: err = %v", err)
	}

	for _, node := range []string{"mac", "a100"} {
		row, err := st.NodeByUUID(node)
		if err != nil {
			t.Fatal(err)
		}
		reqs := map[string][]string{"gpuworks.ai/node": {node}}
		dep, err := createDeploymentWithRequirements(st, &store.Deployment{Name: "pinned-" + node, NodeID: row.ID, Placement: `{"gpus":[0],"tp":1}`, Replicas: 1}, reqs)
		if err != nil {
			t.Fatal(err)
		}
		next := *dep
		next.Replicas = 2
		growth, edit := s.CheckPinnedReplicaGrowth(dep, 1, 2), s.CheckEditedPinnedReplicas(dep, &next, reqs)
		refused := node == "a100"
		if containsProductCode(growth, messages.ErrorPinnedGPUsTooFew) != refused || containsProductCode(edit, messages.ErrorPinnedGPUsTooFew) != refused {
			t.Fatalf("%s: growth = %v, edit = %v, want refused %v", node, growth, edit, refused)
		}
	}
}
