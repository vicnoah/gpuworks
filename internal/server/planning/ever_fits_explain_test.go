package planning

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// A pool where nothing fits is explained by a node the template's hardware
// contract takes, whatever order the nodes come in (GWKS-714): a 910B W4A8
// template at tp=4 on a fleet of a Kunlun P800 node and a 910B4 node with
// 32 GiB cards is refused for the 910B4 node's memory, with the figures, not
// for the P800 cards the template never runs on. Only when the template takes
// no node's cards is a node it does not take the answer.
//
// go test ./internal/server/planning -run TestEverFitsExplainsWithANodeTheTemplateTakes
func TestEverFitsExplainsWithANodeTheTemplateTakes(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "ever_fits_explain"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/ever-fits-w4a8", Name: "ever-fits-w4a8", WeightBytes: 360 << 30})
	if err != nil {
		t.Fatal(err)
	}
	node := func(id uint, name, vendor, card, arch string, memory int64) *store.Node {
		n := &store.Node{ID: id, UUID: name, Name: name, OS: "linux", Arch: "arm64", RuntimeDriver: "docker", GPUVendor: vendor}
		for index := 0; index < 8; index++ {
			n.GPUs = append(n.GPUs, store.GPU{Index: index, Name: card, Vendor: vendor, ArchID: arch, MemoryTotal: memory})
		}
		return n
	}
	p800 := node(1, "p800-node", "kunlunxin", "P800 PCIe", "kl3", 96<<30)
	ascend := node(2, "ascend-910b4", "ascend", "Ascend 910B4", "ascend910b", 32<<30)
	template := deploy.CatalogSelection{SpecName: "w4a8-vllm-ascend-910b-tp4", GPUs: []byte(`{"vendor":"ascend","name":"(^|[^A-Za-z0-9])910B[A-Za-z0-9]*([^A-Za-z0-9]|$)"}`)}
	build := func(n *store.Node) (LaunchRequest, deploy.CatalogSelection, error) {
		return LaunchRequest{
			Engine: "vllm", Model: model, Node: n, Placement: Placement{TP: 4}, Selection: template,
			Topology: DistTopology{NNodes: 1, Role: "standalone"}, ModelMount: "/model",
			Source: LaunchSourceFromDeployment(&store.Deployment{Image: "registry.example/vllm-ascend:v1"}), ServedName: "ever-fits-w4a8",
		}, template, nil
	}
	for _, order := range [][]*store.Node{{p800, ascend}, {ascend, p800}} {
		_, never, err := EverFits(t.Context(), st, storeNetworks(st), order, NodeFacts{}, nil, build)
		if err != nil {
			t.Fatalf("order %s, %s: %v", order[0].Name, order[1].Name, err)
		}
		if never == nil || never.Pool != 2 || never.Shapes != 2 {
			t.Fatalf("order %s, %s: never = %+v, want a pool of 2 nodes in 2 shapes that nothing fits", order[0].Name, order[1].Name, never)
		}
		if never.Node != "ascend-910b4" || never.Reason.Code != "no_fit" {
			t.Fatalf("order %s, %s: refused on %q for %+v, want ascend-910b4 for no_fit", order[0].Name, order[1].Name, never.Node, never.Reason)
		}
		required, _ := never.Reason.Params["required_bytes"].(int64)
		available, _ := never.Reason.Params["available_bytes"].(int64)
		if required <= available || available <= 0 || available > 32<<30 {
			t.Fatalf("order %s, %s: memory figures %+v, want what a 32 GiB card is short of", order[0].Name, order[1].Name, never.Reason.Params)
		}
	}

	// No node the template takes: the answer is still a node, refused for
	// its cards.
	_, never, err := EverFits(t.Context(), st, storeNetworks(st), []*store.Node{p800}, NodeFacts{}, nil, build)
	if err != nil || never == nil || never.Node != "p800-node" || never.Reason.Code != "placement_rejected" {
		t.Fatalf("only the P800 node: never = %+v err = %v, want it refused for its cards", never, err)
	}
}
