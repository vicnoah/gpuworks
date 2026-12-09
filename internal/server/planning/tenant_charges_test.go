package planning

import (
	"reflect"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/countlimit"
	"gpuworks.ai/gpuworks/internal/server/nodelabel"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// chargesFixture is two nodes, one with two 80 GiB A100s and one with an
// 80 GiB H100, and a deployment in the default tenant and one in tenant 2.
func chargesFixture(t *testing.T) (st *store.Store, a, b *store.Node, mine, theirs *store.Deployment) {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, "planning_charges_"+strings.ReplaceAll(t.Name(), "/", "_")), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node := func(name, gpu string, cards int) *store.Node {
		n, err := st.RegisterNode(name, store.HashToken(name), name)
		if err != nil {
			t.Fatal(err)
		}
		for i := range cards {
			g := store.GPU{NodeID: n.ID, Index: i, UUID: name + "-gpu-" + string(rune('0'+i)), Vendor: "nvidia", Name: gpu, ComputeCapability: "8.0", MemoryTotal: 80 << 30}
			if err := st.DB().Create(&g).Error; err != nil {
				t.Fatal(err)
			}
			n.GPUs = append(n.GPUs, g)
		}
		return n
	}
	a, b = node("charges-a", "A100-SXM4-80GB", 2), node("charges-b", "H100 80GB HBM3", 1)
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	dora, _, err := st.InTenant(store.DefaultTenantID).CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	carol, _, err := st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	if mine, err = createDeployment(st, &store.Deployment{Name: "mine", Engine: "vllm", State: "active", OwnerAccountID: dora.ID}); err != nil {
		t.Fatal(err)
	}
	if theirs, err = createDeployment(st, &store.Deployment{Name: "theirs", Engine: "vllm", State: "active", TenantID: 2, OwnerAccountID: carol.ID,
		QuickParams: `{"gpu_mem_util":0.5}`}); err != nil {
		t.Fatal(err)
	}
	return st, a, b, mine, theirs
}

// Each tenant is charged the cards its live instances hold, by model, and
// the memory the ledger charges them: a whole card's memory without a
// claim, the claim of a slice, a slice from before claims were recorded at
// its deployment's estimate (read with the others in one read). A stopped
// instance holds nothing, one on its way out (draining, pending removal,
// removing: a replica of a lost node) is not counted, and another tenant's
// instances on the same card are never counted.
//
//	go test -tags tenantguard -run 'TestTenantCharges|TestLaunchAsk|TestCountLimitUsage' ./internal/server/planning/
func TestTenantChargesCountEachTenantsCards(t *testing.T) {
	st, a, b, mine, theirs := chargesFixture(t)
	if got, err := tenantCharges(st); err != nil || len(got) != 0 {
		t.Fatalf("no instances = %v, %v", got, err)
	}
	legacy := &store.Instance{UUID: "theirs-legacy", DeploymentID: theirs.ID, NodeID: b.ID, State: proto.InstRunning, GPUIndexes: "[0]", NNodes: 1,
		DesiredStateJSON: `{"engine":"vllm","vram_limit_bytes":17179869184}`}
	for _, inst := range []*store.Instance{
		{UUID: "mine-whole", DeploymentID: mine.ID, NodeID: a.ID, State: proto.InstRunning, GPUIndexes: "[0,1]", NNodes: 1},
		{UUID: "mine-slice", DeploymentID: mine.ID, NodeID: b.ID, State: proto.InstStarting, GPUIndexes: "[0]", NNodes: 1, DesiredStateJSON: `{"memory_claim_bytes":21474836480}`},
		{UUID: "mine-stopped", DeploymentID: mine.ID, NodeID: b.ID, State: proto.InstStopped, GPUIndexes: "[0]", NNodes: 1},
		{UUID: "mine-removing", DeploymentID: mine.ID, NodeID: a.ID, State: proto.InstRemoving, GPUIndexes: "[0]", NNodes: 1},
		{UUID: "mine-draining", DeploymentID: mine.ID, NodeID: a.ID, State: proto.InstDraining, GPUIndexes: "[1]", NNodes: 1},
		{UUID: "mine-pending-removal", DeploymentID: mine.ID, NodeID: b.ID, State: proto.InstPendingRemoval, GPUIndexes: "[0]", NNodes: 1},
		{UUID: "theirs-slice", DeploymentID: theirs.ID, NodeID: a.ID, State: proto.InstRunning, GPUIndexes: "[1]", NNodes: 1, DesiredStateJSON: `{"memory_claim_bytes":10737418240}`},
		legacy,
	} {
		if _, err := st.CreateInstance(inst); err != nil {
			t.Fatal(err)
		}
	}
	got, err := tenantCharges(st)
	if err != nil {
		t.Fatal(err)
	}
	_, _, family, _ := nodeGPUProfile(b)
	legacyClaim := instanceClaim(st, legacy, family)
	if legacyClaim <= 0 || legacyClaim >= 80<<30 {
		t.Fatalf("the legacy slice's estimate = %d", legacyClaim)
	}
	want := map[store.TenantID]*cardCharge{
		store.DefaultTenantID: {Cards: 3, ByModel: map[string]int64{"A100-SXM4-80GB": 2, "H100 80GB HBM3": 1}, MemoryBytes: 160<<30 + 20<<30},
		2:                     {Cards: 2, ByModel: map[string]int64{"A100-SXM4-80GB": 1, "H100 80GB HBM3": 1}, MemoryBytes: 10<<30 + legacyClaim},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("charges = %+v / %+v, want %+v / %+v", got[1], got[2], want[1], want[2])
	}
}

// A launch asks what its planned instances would hold, by the same
// arithmetic, before any row is written, its models sorted; a card its
// node no longer reports is a card of no known model charged the claim
// alone, and a memory-limited slice without a claim is sized from its
// deployment's gpu_mem_util as the usage sizes it.
func TestLaunchAskIsTheGenerationsCards(t *testing.T) {
	st, a, b, mine, theirs := chargesFixture(t)
	got := LaunchAsk(mine, []*store.Node{b, a, b}, []*store.Instance{
		{UUID: "leader", DeploymentID: mine.ID, GPUIndexes: "[0]", DesiredStateJSON: `{"memory_claim_bytes":1073741824}`},
		{UUID: "follower", DeploymentID: mine.ID, GPUIndexes: "[0]"},
		{UUID: "gone", DeploymentID: mine.ID, GPUIndexes: "[5]", DesiredStateJSON: `{"memory_claim_bytes":1073741824}`},
	})
	want := countlimit.Ask{Cards: 3, Models: []countlimit.ModelCards{{Model: "A100-SXM4-80GB", Cards: 1}, {Model: "H100 80GB HBM3", Cards: 1}}, MemoryBytes: 80<<30 + 2<<30}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("launch ask = %+v, want %+v", got, want)
	}
	if got := LaunchAsk(mine, nil, nil); !reflect.DeepEqual(got, countlimit.Ask{}) {
		t.Fatalf("an empty launch = %+v", got)
	}
	slice := &store.Instance{UUID: "theirs-slice", DeploymentID: theirs.ID, NodeID: b.ID, State: proto.InstRunning, GPUIndexes: "[0]", NNodes: 1,
		DesiredStateJSON: `{"engine":"vllm","vram_limit_bytes":17179869184}`}
	_, _, family, _ := nodeGPUProfile(b)
	if got, want := LaunchAsk(theirs, []*store.Node{b}, []*store.Instance{slice}).MemoryBytes, instanceClaim(st, slice, family); got != want || want <= 0 {
		t.Fatalf("a slice without a claim asks %d, want its deployment's estimate %d", got, want)
	}
}

// What a drain's replacement takes over from is what the replaced
// instances hold by the usage's arithmetic, and nothing for one the usage
// no longer counts (draining, being removed) or whose node is unknown.
//
//	go test -tags tenantguard -run 'TestLaunchAsk|TestReplacedAsk' ./internal/server/planning/
func TestReplacedAskIsWhatTheUsageCounts(t *testing.T) {
	_, a, b, mine, _ := chargesFixture(t)
	running := &store.Instance{UUID: "running", DeploymentID: mine.ID, NodeID: a.ID, State: proto.InstRunning, GPUIndexes: "[0]"}
	want := LaunchAsk(mine, []*store.Node{a}, []*store.Instance{running})
	if want.Cards != 1 || len(want.Models) != 1 {
		t.Fatalf("the premise: one A100 card, got %+v", want)
	}
	if got := ReplacedAsk(mine, []*store.Node{a}, []*store.Instance{running}); !reflect.DeepEqual(got, want) {
		t.Fatalf("a running replica = %+v, want %+v", got, want)
	}
	for _, state := range []string{proto.InstDraining, proto.InstPendingRemoval, proto.InstRemoving} {
		leaving := *running
		leaving.State = state
		if got := ReplacedAsk(mine, []*store.Node{a}, []*store.Instance{&leaving}); !reflect.DeepEqual(got, countlimit.Ask{}) {
			t.Fatalf("%s = %+v, want nothing: the usage does not count it", state, got)
		}
	}
	if got := ReplacedAsk(mine, []*store.Node{nil, b}, []*store.Instance{running, {UUID: "b", DeploymentID: mine.ID, NodeID: b.ID, State: proto.InstRunning, GPUIndexes: "[0]"}}); got.Cards != 1 {
		t.Fatalf("an unknown node and a known one = %+v, want only the known one's card", got)
	}
}

// The usage joins each tenant's cards with its deployments not being
// deleted; a tenant with deployments and no instance holds no card.
func TestCountLimitUsageJoinsCardsAndDeployments(t *testing.T) {
	st, a, _, mine, theirs := chargesFixture(t)
	if _, err := st.CreateInstance(&store.Instance{UUID: "mine-1", DeploymentID: mine.ID, NodeID: a.ID, State: proto.InstRunning, GPUIndexes: "[0]", NNodes: 1}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDeploymentState(theirs.ID, store.DeployStopped); err != nil {
		t.Fatal(err)
	}
	got, err := CountLimitUsage(st)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uint]countlimit.Usage{
		1: {Cards: 1, CardsByModel: map[string]int64{"A100-SXM4-80GB": 1}, MemoryBytes: 80 << 30, Deployments: 1},
		2: {Deployments: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
}

// A write asks the least its replicas would hold: the fewest whole cards a
// replica takes, each charged its memory limit or the smallest card of the
// node, of the node's model only when its cards are of one.
func TestIntentAskIsTheLeastAReplicaHolds(t *testing.T) {
	_, a, b, _, _ := chargesFixture(t)
	mixed := *a
	mixed.GPUs = append(append([]store.GPU(nil), a.GPUs...), b.GPUs[0])
	mixed.GPUs[2].Index, mixed.GPUs[2].MemoryTotal = 2, 40<<30
	apple := *a
	onA, onB := nodelabel.Requirements{nodelabel.KeyNode: {a.UUID}}, nodelabel.Requirements{nodelabel.KeyNode: {b.UUID}}
	pool := nodelabel.Requirements{nodelabel.KeyNode: {a.UUID, b.UUID}}
	apple.GPUs = []store.GPU{{NodeID: a.ID, Index: 0, Vendor: "apple", Name: "Apple M3 Max", MemoryTotal: 64 << 30}}
	for _, c := range []struct {
		name     string
		dep      store.Deployment
		node     *store.Node
		reqs     nodelabel.Requirements
		replicas int
		want     countlimit.Ask
	}{
		{"cards the pool picks: only how many", store.Deployment{Placement: `{"tp":2}`}, a, onA, 3, countlimit.Ask{Cards: 6}},
		{"a memory limit charges the limit", store.Deployment{Placement: `{"tp":1}`, VRAMLimitBytes: 8 << 30}, b, onB, 2, countlimit.Ask{Cards: 2, MemoryBytes: 16 << 30}},
		{"pinned A100s: their model and a whole card each", store.Deployment{Placement: `{"tp":2,"gpus":[0,1]}`}, a, onA, 3,
			countlimit.Ask{Cards: 6, Models: []countlimit.ModelCards{{Model: "A100-SXM4-80GB", Cards: 6}}, MemoryBytes: 6 * 80 << 30}},
		{"pinned with a memory limit: the limit, the model", store.Deployment{Placement: `{"tp":1,"gpus":[0]}`, VRAMLimitBytes: 8 << 30}, b, onB, 2,
			countlimit.Ask{Cards: 2, Models: []countlimit.ModelCards{{Model: "H100 80GB HBM3", Cards: 2}}, MemoryBytes: 16 << 30}},
		{"pinned on mixed cards: no model, the smallest pinned card", store.Deployment{Placement: `{"tp":1,"gpus":[0,2]}`}, &mixed, onA, 1,
			countlimit.Ask{Cards: 1, MemoryBytes: 40 << 30}},
		{"pinned on cards shared by memory: no whole card's memory", store.Deployment{Placement: `{"tp":1,"gpus":[0]}`}, &apple, onA, 1,
			countlimit.Ask{Cards: 1, Models: []countlimit.ModelCards{{Model: accelerator.NormalizeGPUName(apple.GPUs[0].Name), Cards: 1}}}},
		{"pinned, but the requirements name a pool: only how many", store.Deployment{Placement: `{"tp":2,"gpus":[0,1]}`}, a, pool, 3, countlimit.Ask{Cards: 6}},
		{"pinned, with requirements naming another node: only how many", store.Deployment{Placement: `{"tp":1,"gpus":[0]}`}, a, onB, 1, countlimit.Ask{Cards: 1}},
		{"pinned cards the node does not report: only how many", store.Deployment{Placement: `{"tp":1,"gpus":[7]}`}, a, onA, 1, countlimit.Ask{Cards: 1}},
		{"a replica over two nodes: its cards alone", store.Deployment{Placement: `{"tp":2,"pp":2,"gpus":[0,1]}`, NNodes: 2}, a, onA, 1, countlimit.Ask{Cards: 4}},
		{"a replica over two nodes with a memory limit: the limit per card", store.Deployment{Placement: `{"tp":2,"pp":2}`, NNodes: 2, VRAMLimitBytes: 8 << 30}, a, onA, 1,
			countlimit.Ask{Cards: 4, MemoryBytes: 32 << 30}},
		{"no node known: cards alone", store.Deployment{Placement: `{"tp":4,"gpus":[0,1,2,3]}`}, nil, nil, 1, countlimit.Ask{Cards: 4}},
		{"an unreadable placement: one card", store.Deployment{Placement: `{`}, nil, nil, 2, countlimit.Ask{Cards: 2}},
		{"no replica asks nothing", store.Deployment{Placement: `{"tp":2}`}, a, onA, 0, countlimit.Ask{}},
	} {
		if got := IntentAsk(&c.dep, c.node, c.reqs, c.replicas); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}
