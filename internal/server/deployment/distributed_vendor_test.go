package deployment

import (
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/placement"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// distributedVendorStore holds two online nodes per given card: their GPU
// vendor and card come from the agent's report, as on a real node.
func distributedVendorStore(t *testing.T, cards map[string]proto.GPUInfo, vendors map[string]string) *store.Store {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	i := 0
	for _, uuid := range []string{"rank-0", "rank-1"} {
		if _, err := st.RegisterNode(uuid, store.HashToken("t"), uuid); err != nil {
			t.Fatal(err)
		}
		card := cards[uuid]
		second := card
		second.Index = 1
		if err := st.UpdateNodeStatus(uuid, proto.NodeStatus{
			Sys: proto.SysInfo{Hostname: uuid, GPUVendor: vendors[uuid]}, Network: testManagement("10.0.0." + string(rune('1'+i))),
			GPUs: []proto.GPUInfo{card, second},
		}); err != nil {
			t.Fatal(err)
		}
		i++
	}
	return st
}

// A manual multi-node replica that spans GPU vendors is refused when the
// request is checked (create, evaluate and the node-list edit share this
// check): the ranks could never form one collective group (GWKS-590, ADR
// 0057 2026-12-02 revision). The refusal names the rank, its node and both
// vendors.
func TestPrepareDistributedDeployRequestRefusesMixedVendors(t *testing.T) {
	st := distributedVendorStore(t, map[string]proto.GPUInfo{
		"rank-0": {Index: 0, Name: "NVIDIA H20", Vendor: "nvidia", ComputeCapability: "9.0", MemoryTotalBytes: 96 << 30, Healthy: true},
		"rank-1": {Index: 0, Name: "PPU-ZW810E", Vendor: "ppu", MemoryTotalBytes: 96 << 30, Healthy: true},
	}, map[string]string{"rank-0": "nvidia", "rank-1": "ppu"})
	req := dto.DeployRequest{NodeUUIDs: []string{"rank-0", "rank-1"}, NNodes: 2, Placement: &placement.Document{TP: degree(2)}}
	_, err := (&Service{d: Deps{Store: st}}).PrepareDistributedDeployRequest(&req, 1)
	var productErr *messages.ProductError
	if !errors.As(err, &productErr) || productErr.Code() != messages.ErrorDistributedVendorMismatch {
		t.Fatalf("err = %v, want %s", err, messages.ErrorDistributedVendorMismatch)
	}
	params := productErr.Params()
	if params["rank"] != 1 || params["node"] != "rank-1" || params["vendor"] != "ppu" || params["expected_vendor"] != "nvidia" {
		t.Fatalf("params = %v", params)
	}
	if field := distributedErrorField(err, evaluationPlacement(&req)); field != "node_uuids" {
		t.Fatalf("evaluate field = %q, want node_uuids", field)
	}
}

// Mixed architectures of one vendor are not refused (the user's choice for
// GWKS-590): H20 with RTX 3090 passes the request check, and evaluate warns.
func TestPrepareDistributedDeployRequestKeepsMixedArchitecturesOfOneVendor(t *testing.T) {
	st := distributedVendorStore(t, map[string]proto.GPUInfo{
		"rank-0": {Index: 0, Name: "NVIDIA H20", Vendor: "nvidia", ComputeCapability: "9.0", MemoryTotalBytes: 96 << 30, Healthy: true},
		"rank-1": {Index: 0, Name: "NVIDIA GeForce RTX 3090", Vendor: "nvidia", ComputeCapability: "8.6", MemoryTotalBytes: 24 << 30, Healthy: true},
	}, map[string]string{"rank-0": "nvidia", "rank-1": "nvidia"})
	req := dto.DeployRequest{NodeUUIDs: []string{"rank-0", "rank-1"}, NNodes: 2, Placement: &placement.Document{TP: degree(2)}}
	nodes, err := (&Service{d: Deps{Store: st}}).PrepareDistributedDeployRequest(&req, 1)
	if err != nil {
		t.Fatalf("mixed architectures of one vendor refused: %v", err)
	}
	// The architecture is read from the cards, as evaluate reads the rank
	// nodes it previews.
	withCards := make([]*store.Node, 0, len(nodes))
	for _, node := range nodes {
		loaded, err := st.NodeWithGPUs(node.UUID)
		if err != nil {
			t.Fatal(err)
		}
		withCards = append(withCards, loaded)
	}
	warnings := distributedArchWarnings(withCards)
	if len(warnings) != 1 || warnings[0].Code != messages.WarningDistributedArchMixed {
		t.Fatalf("warnings = %+v, want one %s", warnings, messages.WarningDistributedArchMixed)
	}
	if p := warnings[0].Params; p["rank"] != 1 || p["node"] != "rank-1" || p["arch"] != "ampere" || p["expected_arch"] != "hopper" {
		t.Fatalf("warning params = %v", p)
	}
}
