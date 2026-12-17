package planning

import (
	"context"
	"errors"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// kvImageFixture is a store with one catalog image declaring KV offload
// facts (ADR 0098), one model and one node reporting kernel.
func kvImageFixture(t *testing.T, name string, image store.Image, kernel string) (*store.Store, *store.Model, *store.Node) {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, "planning_kv_image_"+name), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	image.Source, image.Enabled, image.Engine = "official", true, "vllm"
	if _, err := st.UpsertImage(&image); err != nil {
		t.Fatal(err)
	}
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/fixture-0.6b", Name: "fixture", WeightBytes: 1 << 30, Arch: "qwen3"})
	if err != nil {
		t.Fatal(err)
	}
	node, err := st.RegisterNode(name+"-node", store.HashToken("token"), name+"-node")
	if err != nil {
		t.Fatal(err)
	}
	node.Kernel = kernel
	node.GPUs = []store.GPU{{Index: 0, MemoryTotal: 80 << 30, Vendor: "nvidia", ArchID: "sm_80", ComputeCapability: "8.0"}}
	return st, model, node
}

func kvImageRequest(model *store.Model, node *store.Node, image string, quick deploy.LaunchConfig) LaunchRequest {
	selection, _ := deploy.DecodeCatalogSelection([]byte(`{"engine":"vllm","spec_name":"plain","spec_source":"upstream"}`))
	quick.MaxModelLen = 2048
	return LaunchRequest{
		Engine: "vllm", Model: model, Node: node, Selection: selection, Preview: true,
		Placement: Placement{GPUIndexes: []int{0}}, Topology: DistTopology{NNodes: 1, Role: "leader"},
		ModelMount: deploy.DefaultModelMount, ServedName: "fixture", Quick: quick,
		Source: LaunchSourceFromRequest(image, deploy.ContainerOverrides{}, deploy.ResourceLayer{}),
	}
}

var diskTier = deploy.LaunchConfig{KVOffloadingSize: 2, KVDiskOffload: true, SharedKVDir: "/kv-cache"}

// The launch reads its image's declaration from the catalog: the tier the
// image cannot run is refused, and the HMA flag it needs is in the preview.
func TestPlanLaunchHoldsTheLaunchToItsImagesKVDeclaration(t *testing.T) {
	const ref = "registry.example/vllm:needs-hma-off"
	st, model, node := kvImageFixture(t, "declaration", store.Image{ImageRef: ref, KVMemoryTier: "supported", KVDiskTier: "unsupported", KVNeedsHMAOff: true}, "6.8.0-147-generic")

	plan, err := PlanLaunch(context.Background(), st, storeNetworks(st), kvImageRequest(model, node, ref, deploy.LaunchConfig{KVOffloadingSize: 2}))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(plan.Resolved.Argv, "--disable-hybrid-kv-cache-manager") {
		t.Fatalf("preview argv = %v, want the flag the image needs", plan.Resolved.Argv)
	}

	_, err = PlanLaunch(context.Background(), st, storeNetworks(st), kvImageRequest(model, node, ref, diskTier))
	var product *messages.ProductError
	if !errors.As(err, &product) || product.Code() != messages.ErrorKVOffloadTierUnsupportedByImage || product.Params()["tier"] != "disk" {
		t.Fatalf("error = %v, want %s for the disk tier", err, messages.ErrorKVOffloadTierUnsupportedByImage)
	}
}

// A node whose kernel is below the image's disk tier floor is refused for a
// launch with the disk tier, and only for that launch.
func TestPlanLaunchRefusesANodeBelowTheImagesDiskTierKernel(t *testing.T) {
	const ref = "registry.example/vllm:disk-floor"
	st, model, node := kvImageFixture(t, "kernel", store.Image{ImageRef: ref, KVDiskMinKernel: "5.14"}, "4.19.90-89.20.v2401.ky10.x86_64")

	plan, err := PlanLaunch(context.Background(), st, storeNetworks(st), kvImageRequest(model, node, ref, diskTier))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Output.Result.OK || plan.Output.Result.Message.Code != scheduler.ReasonKVDiskKernelTooOld {
		t.Fatalf("result = %+v", plan.Output.Result)
	}
	if params := plan.Output.Result.Message.Params; params["kernel"] != node.Kernel || params["min_kernel"] != "5.14" {
		t.Fatalf("params = %v", params)
	}

	plan, err = PlanLaunch(context.Background(), st, storeNetworks(st), kvImageRequest(model, node, ref, deploy.LaunchConfig{KVOffloadingSize: 2}))
	if err != nil || !plan.Output.Result.OK {
		t.Fatalf("the memory tier alone: result = %+v err=%v", plan.Output.Result, err)
	}

	node.Kernel = "5.15.0-113-generic"
	plan, err = PlanLaunch(context.Background(), st, storeNetworks(st), kvImageRequest(model, node, ref, diskTier))
	if err != nil || !plan.Output.Result.OK {
		t.Fatalf("a node at the floor: result = %+v err=%v", plan.Output.Result, err)
	}
}

// The disk tier stated as a raw --kv-transfer-config, with no quick
// parameter, is the disk tier all the same: the floor reads the final command.
func TestPlanLaunchHoldsARawDiskTierToTheKernelFloor(t *testing.T) {
	const ref = "registry.example/vllm:raw-disk-floor"
	st, model, node := kvImageFixture(t, "raw-disk", store.Image{ImageRef: ref, KVDiskMinKernel: "5.14"}, "4.19.90-89.20.v2401.ky10.x86_64")
	req := kvImageRequest(model, node, ref, deploy.LaunchConfig{})
	req.ExtraArgs = []string{"--kv-transfer-config", `{"kv_connector":"OffloadingConnector","kv_role":"kv_both","kv_connector_extra_config":{"spec_name":"TieringOffloadingSpec","cpu_bytes_to_use":1073741824,"secondary_tiers":[{"type":"fs","root_dir":"/kv","n_read_threads":4,"n_write_threads":4}]}}`}
	plan, err := PlanLaunch(context.Background(), st, storeNetworks(st), req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Output.Result.OK || plan.Output.Result.Message.Code != scheduler.ReasonKVDiskKernelTooOld {
		t.Fatalf("result = %+v", plan.Output.Result)
	}
}

func TestMooncakeImageAdmissionOnStoredLaunch(t *testing.T) {
	const ref = "registry.example/vllm:without-mooncake"
	st, model, node := kvImageFixture(t, "mooncake", store.Image{ImageRef: ref, MooncakeSupported: new(false)}, "6.8.0")
	req := kvImageRequest(model, node, ref, deploy.LaunchConfig{})
	req.Preview = false
	req.APIPort = 31000
	req.PD = &deploy.PDLaunch{Mode: "vllm-mooncake", Role: "decode"}
	plan, err := PlanLaunch(t.Context(), st, storeNetworks(st), req)
	if err != nil {
		t.Fatal(err)
	}
	reason := plan.Output.Result.Message
	if plan.Output.Result.OK || reason.Code != scheduler.ReasonPDMooncakeImageUnsupported || reason.Params["image"] != ref || reason.Params["mode"] != req.PD.Mode {
		t.Fatalf("expected an actionable refusal for an existing deployment, got %+v", reason)
	}
}
