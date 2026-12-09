package planning

import (
	"encoding/json"
	"maps"
	"slices"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/countlimit"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/nodelabel"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// cardCharge is what instances hold of the cards they run on, as a count
// limit counts it (ADR 0102 decision 1): one card per card an instance
// holds, a shared slice included, and the memory the card ledger charges
// for it (allocateInstances), a sleeper charged as awake.
type cardCharge struct {
	Cards int64
	// ByModel are the cards by GPU model (the value of the system label
	// gpuworks.ai/gpu-model); nil when no card's model is known.
	ByModel     map[string]int64
	MemoryBytes int64
}

// add charges inst on node, whose claim per card is claim (0 for the whole
// card): the ledger's arithmetic without the sleepers' residue, which a
// count limit does not give back. A card the node no longer reports counts
// as a card of no known model, charged the claim alone.
func (c *cardCharge) add(node *store.Node, inst *store.Instance, claim int64) {
	var owned []store.GPU
	if node != nil {
		owned = node.OwnedGPUs()
	}
	for _, index := range parseInts(inst.GPUIndexes) {
		c.Cards++
		var gpu *store.GPU
		for i := range owned {
			if owned[i].Index == index {
				gpu = &owned[i]
				break
			}
		}
		if gpu == nil {
			c.MemoryBytes += max(claim, 0)
			continue
		}
		if claim > 0 {
			c.MemoryBytes += min(claim, gpu.MemoryTotal)
		} else {
			c.MemoryBytes += gpu.MemoryTotal
		}
		if model := accelerator.NormalizeGPUName(gpu.Name); model != "" {
			if c.ByModel == nil {
				c.ByModel = map[string]int64{}
			}
			c.ByModel[model]++
		}
	}
}

// LaunchAsk is what the instances of one generation of dep, planned on
// their nodes and not written yet, would hold: what the launch asks of its
// tenant's count limits (ADR 0102 decision 3.2), by the arithmetic the
// usage is counted with. A memory-limited slice without a recorded claim is
// sized from dep's gpu_mem_util; nothing is read.
func LaunchAsk(dep *store.Deployment, nodes []*store.Node, insts []*store.Instance) countlimit.Ask {
	residue := newResidues(nil)
	util := gpuMemUtilOf(dep.QuickParams)
	residue.gpuMemUtil = func(uint) (float64, bool) { return util, true }
	var c cardCharge
	for i, inst := range insts {
		_, _, archFamily, _ := nodeGPUProfile(nodes[i])
		c.add(nodes[i], inst, residue.claim(inst, archFamily))
	}
	ask := countlimit.Ask{Cards: c.Cards, MemoryBytes: c.MemoryBytes}
	for _, model := range slices.Sorted(maps.Keys(c.ByModel)) {
		ask.Models = append(ask.Models, countlimit.ModelCards{Model: model, Cards: c.ByModel[model]})
	}
	return ask
}

// ReplacedAsk is what insts, the instances of dep a replacement launch
// takes over from (a drain that starts the new replica before it stops
// the old one), hold of the count limits now, by the arithmetic the usage
// counts with: the launch is judged on what it holds beyond them (ADR 0102
// decision 3.2), so a tenant at its limit can still move work off a node.
// An instance the usage no longer counts (charged) holds nothing here.
// nodes[i] is insts[i]'s node; nothing is read.
func ReplacedAsk(dep *store.Deployment, nodes []*store.Node, insts []*store.Instance) countlimit.Ask {
	keptNodes, kept := make([]*store.Node, 0, len(insts)), make([]*store.Instance, 0, len(insts))
	for i, inst := range insts {
		if nodes[i] != nil && charged(inst) {
			keptNodes, kept = append(keptNodes, nodes[i]), append(kept, inst)
		}
	}
	return LaunchAsk(dep, keptNodes, kept)
}

// CountLimitReads are the store reads CountLimitUsage counts from, each
// one read of the whole installation (*store.Store has them).
type CountLimitReads interface {
	LiveInstanceCharges() ([]store.Instance, error)
	DeploymentCountsAcrossTenants() (map[store.TenantID]int64, error)
	LaunchConfigsAcrossTenants(ids []uint) (map[uint]string, error)
	NodesForLabelsByID(ids []uint, withGPUs bool) ([]store.Node, error)
}

// CountLimitUsage is what every tenant holds of the dimensions a count
// limit counts (ADR 0102 decision 2): the cards and memory of its live
// instances (tenantCharges) and its deployments not being deleted, from
// three reads of the whole installation, whatever its size. It is the
// countlimit.Counter's Reader.
func CountLimitUsage(st CountLimitReads) (map[uint]countlimit.Usage, error) {
	charges, err := tenantCharges(st)
	if err != nil {
		return nil, err
	}
	deployments, err := st.DeploymentCountsAcrossTenants()
	if err != nil {
		return nil, err
	}
	out := make(map[uint]countlimit.Usage, max(len(charges), len(deployments)))
	for tenant, c := range charges {
		out[uint(tenant)] = countlimit.Usage{Cards: c.Cards, CardsByModel: c.ByModel, MemoryBytes: c.MemoryBytes}
	}
	for tenant, n := range deployments {
		u := out[uint(tenant)]
		u.Deployments = n
		out[uint(tenant)] = u
	}
	return out, nil
}

// gpuMemUtilOf is the gpu_mem_util of a deployment's launch configuration,
// 0 (the engine's default) when it states none or does not parse.
func gpuMemUtilOf(quickParams string) float64 {
	var quick deploy.LaunchConfig
	if json.Unmarshal([]byte(quickParams), &quick) != nil {
		return 0
	}
	return quick.GPUMemUtil
}

// charged reports whether a count limit counts inst: it holds a claim on
// its cards and is not on its way out. An instance draining, pending
// removal or being removed serves no new work and is going away; counting
// it would keep the replica that replaces it (a node lost, a rolling
// restart) waiting on its own predecessor, possibly for as long as a lost
// node stays away.
func charged(inst *store.Instance) bool {
	switch inst.State {
	case proto.InstDraining, proto.InstPendingRemoval, proto.InstRemoving:
		return false
	}
	return holdsClaim(inst)
}

// tenantCharges are, by tenant, what the live instances of every node hold,
// from one read of the live instances' charged columns, one of the nodes
// they run on (with their cards) and one of the launch configurations of the memory-limited
// slices that recorded no claim, whatever the fleet's size.
func tenantCharges(st CountLimitReads) (map[store.TenantID]*cardCharge, error) {
	instances, err := st.LiveInstanceCharges()
	if err != nil {
		return nil, err
	}
	ids := make([]uint, 0, len(instances))
	var unclaimed []uint
	seen, seenDep := map[uint]bool{}, map[uint]bool{}
	for i := range instances {
		inst := &instances[i]
		if !charged(inst) {
			continue
		}
		if id := inst.NodeID; !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
		if facts := ledgerFactsOf(inst); facts.MemoryClaimBytes <= 0 && facts.VRAMLimitBytes > 0 && !seenDep[inst.DeploymentID] {
			seenDep[inst.DeploymentID] = true
			unclaimed = append(unclaimed, inst.DeploymentID)
		}
	}
	configs := map[uint]string{}
	if len(unclaimed) > 0 {
		if configs, err = st.LaunchConfigsAcrossTenants(unclaimed); err != nil {
			return nil, err
		}
	}
	nodes, err := st.NodesForLabelsByID(ids, true)
	if err != nil {
		return nil, err
	}
	byID := make(map[uint]*store.Node, len(nodes))
	arch := make(map[uint]string, len(nodes))
	for i := range nodes {
		byID[nodes[i].ID] = &nodes[i]
		_, _, arch[nodes[i].ID], _ = nodeGPUProfile(&nodes[i])
	}
	residue := newResidues(nil)
	residue.gpuMemUtil = func(id uint) (float64, bool) { return gpuMemUtilOf(configs[id]), true }
	out := map[store.TenantID]*cardCharge{}
	for i := range instances {
		inst := &instances[i]
		if !charged(inst) {
			continue
		}
		c := out[inst.TenantID]
		if c == nil {
			c = &cardCharge{}
			out[inst.TenantID] = c
		}
		facts := ledgerFactsOf(inst)
		claim := facts.MemoryClaimBytes
		if claim <= 0 && facts.VRAMLimitBytes > 0 {
			// A memory-limited slice that recorded no claim (one on cards
			// not shared by memory): sized from its deployment's
			// gpu_mem_util, read above with the others.
			claim = residue.claim(inst, arch[inst.NodeID])
		}
		c.add(byID[inst.NodeID], inst, claim)
	}
	return out, nil
}

// IntentAsk is the least that replicas more replicas of dep would hold, as
// a write that asks for them is judged against its tenant's count limits
// before anything is placed (ADR 0102 decision 3.1): the fewest whole cards
// a replica of its placement takes, and per card its memory limit when it
// has one. Which cards a replica gets is the launch's to decide (from the
// deployment's pool, not node alone), so their model and memory count only
// when the operator pinned them and reqs (the deployment's node
// requirements) name node alone, as the launch keeps a pin only then
// (LaunchRequestFor): a whole card each, at the smallest pinned card's memory, as that model when
// every pinned card is of one model, and no memory on cards shared by
// memory, whose claim the scheduler sizes. A replica spanning nodes (a
// multi-node or PD deployment) holds cards beside node: only its cards and
// its memory limit count. A least estimate refuses only what any placement
// would refuse; the launch judges what is actually placed.
func IntentAsk(dep *store.Deployment, node *store.Node, reqs nodelabel.Requirements, replicas int) countlimit.Ask {
	if dep == nil || replicas <= 0 {
		return countlimit.Ask{}
	}
	per, spans, pinned := 0, dep.NNodes > 1, []int(nil)
	if placement, err := ParsePlacement(dep.Placement); err == nil {
		per = leastCardsPerReplica(placement)
		spans = spans || placement.PD != nil || len(placement.Units) > 0
		if placement.OperatorPinned() {
			pinned = placement.GPUIndexes
		}
	}
	cards := int64(max(per, 1)) * int64(replicas)
	ask := countlimit.Ask{Cards: cards}
	if dep.VRAMLimitBytes > 0 {
		ask.MemoryBytes = cards * dep.VRAMLimitBytes
	}
	if named, ok := PinnedNode(reqs); spans || node == nil || len(pinned) == 0 || !ok || named != node.UUID {
		return ask
	}
	model, mixed, smallest, shared, found := "", false, int64(0), false, 0
	for _, gpu := range node.OwnedGPUs() {
		if !slices.Contains(pinned, gpu.Index) {
			continue
		}
		name := accelerator.NormalizeGPUName(gpu.Name)
		if found == 0 {
			model, smallest = name, gpu.MemoryTotal
		}
		found++
		smallest = min(smallest, gpu.MemoryTotal)
		mixed = mixed || name != model
		shared = shared || accelerator.SharedByMemory(gpu.Vendor)
	}
	if found == 0 {
		return ask
	}
	if dep.VRAMLimitBytes <= 0 && !shared {
		ask.MemoryBytes = cards * smallest
	}
	if model != "" && !mixed {
		ask.Models = []countlimit.ModelCards{{Model: model, Cards: cards}}
	}
	return ask
}
