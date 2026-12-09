package planning

import (
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// suggestEviction must skip a replica by the same predicate every other reader
// uses. The intent and the reported level were spelled out by hand here
// (InstanceSleepIntent > 0 || SleepLevel > 0), which happened to agree with
// planning.InstanceAsleep — the point of this test is that it keeps agreeing
// through ONE spelling. An instance ordered to sleep is already refused by the
// gateway, so suggesting it for eviction offers the operator a replica that is
// on its way out anyway, and the card it would release is already spoken for.
//
// The drain window (order given, engine silent) is the case that separates the
// two spellings: intent 1, reported level 0.
func TestEvictionSkipsAnInstanceOrderedAsleepBeforeTheEngineReports(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "planning_evict_intent_"+strings.ReplaceAll(t.Name(), "/", "_")), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node, err := st.RegisterNode("evict-intent-node", store.HashToken("token"), "evict-intent-node")
	if err != nil {
		t.Fatal(err)
	}
	node.GPUs = []store.GPU{{Index: 0, UUID: "gpu-0", Vendor: "nvidia", ArchID: "sm_80", ComputeCapability: "8.0", MemoryTotal: 16 << 30}}
	dep, err := createDeployment(st, &store.Deployment{Name: "sleepable-intent", ModelID: 1, NodeID: node.ID, ServedName: "intent", Engine: "vllm", Sleepable: true, State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "sleep-intent", DeploymentID: dep.ID, NodeID: node.ID, State: "running", GPUIndexes: "[0]", DesiredStateJSON: sleepSpec("sleep-intent", 0)}); err != nil {
		t.Fatal(err)
	}
	req := scheduler.Request{WeightBytes: 8 << 30, HeadCount: 8, GPUMemUtil: deploy.DefaultGPUMemUtil("vllm")}
	// Awake first: the instance is a legitimate eviction candidate, which is
	// what makes its disappearance below meaningful.
	if got := suggestEviction(st, node, req, ledgerView{}, store.DefaultTenantID); len(got) != 1 || got[0].InstanceUUID != "sleep-intent" {
		t.Fatalf("awake instance not suggested: %+v", got)
	}

	// Now order the sleep and leave the reported level at 0: the drain window.
	if err := st.OrderInstancesSleep(dep.ID, []string{"sleep-intent"}, 1, "wait"); err != nil {
		t.Fatal(err)
	}
	inst, err := st.InstanceByUUID("sleep-intent")
	if err != nil {
		t.Fatal(err)
	}
	if inst.SleepIntent() != 1 || inst.SleepLevel != 0 {
		t.Fatalf("fixture intent=%d level=%d, want an order in flight (1, 0)", inst.SleepIntent(), inst.SleepLevel)
	}
	if got := suggestEviction(st, node, req, ledgerView{}, store.DefaultTenantID); got != nil {
		t.Fatalf("suggested evicting an instance already ordered to sleep: %+v", got)
	}
}

// The deploy form offers to put the suggested instances to sleep, so it
// suggests only the launch's tenant's: another tenant's sleepable instance on
// the card is neither named nor counted toward the room the suggestion makes
// (ADR 0099 decision 7). Both tenants hold the one card, so sleeping the
// launch tenant's instance alone does not make room: the suggestion is nil.
// Counting the other's as freed would offer the launch tenant's instance, and
// naming it would offer both. Without the other's, the launch tenant's alone
// is offered, which shows the fixture makes room at all.
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestEvictionSuggestsOnlyTheLaunchTenantsInstances ./internal/server/planning/
func TestEvictionSuggestsOnlyTheLaunchTenantsInstances(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "planning_evict_tenant"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node, err := st.RegisterNode("evict-tenant-node", store.HashToken("token"), "evict-tenant-node")
	if err != nil {
		t.Fatal(err)
	}
	node.GPUs = []store.GPU{{Index: 0, UUID: "gpu-0", Vendor: "nvidia", ArchID: "sm_80", ComputeCapability: "8.0", MemoryTotal: 16 << 30}}
	mine, err := createDeployment(st, &store.Deployment{Name: "mine", ModelID: 1, NodeID: node.ID, ServedName: "mine", Engine: "vllm", Sleepable: true, State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "mine-1", DeploymentID: mine.ID, NodeID: node.ID, State: "running", GPUIndexes: "[0]"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	carol, _, err := st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := createDeployment(st, &store.Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "their-secret", ModelID: 1, NodeID: node.ID, ServedName: "their-secret", Engine: "vllm", Sleepable: true, State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "their-secret-1", DeploymentID: theirs.ID, NodeID: node.ID, State: "running", GPUIndexes: "[0]"}); err != nil {
		t.Fatal(err)
	}
	req := scheduler.Request{WeightBytes: 8 << 30, HeadCount: 8, GPUMemUtil: deploy.DefaultGPUMemUtil("vllm")}
	if got := suggestEviction(st, node, req, ledgerView{}, store.DefaultTenantID); got != nil {
		t.Fatalf("with another tenant's instance on the card the suggestion = %+v, want none", got)
	}
	if got := suggestEviction(st, node, req, ledgerView{}, 2); got != nil {
		t.Fatalf("tenant 2's launch was offered = %+v, want none", got)
	}
	if err := st.DeleteInstance("their-secret-1"); err != nil {
		t.Fatal(err)
	}
	if got := suggestEviction(st, node, req, ledgerView{}, store.DefaultTenantID); len(got) != 1 || got[0].InstanceUUID != "mine-1" {
		t.Fatalf("alone on the card the launch tenant's instance was not offered: %+v", got)
	}
}
