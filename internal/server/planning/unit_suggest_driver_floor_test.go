package planning

import (
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/netplan"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func driverSuggestFacts(floor *deploy.DriverFloor, ranks int, drivers ...string) UnitSuggestFacts {
	ib := netplan.Network{ID: 7, Name: "ib"}
	var nodes []store.Node
	var resolved netplan.Resolution
	for i, driver := range drivers {
		node := suggestNode(uint(i+1), "nvidia", "9.0", 1)
		node.Framework, node.GPUDriver, node.Name = "cuda", driver, driver
		nodes = append(nodes, node)
		resolved = append(resolved, netplan.Resolved{NodeID: node.ID, Role: netplan.RoleCompute, Network: ib, IP: "10.0.0.1", Source: netplan.SourceNode})
	}
	return UnitSuggestFacts{Nodes: nodes, Facts: NodeFacts{Networks: resolved}, Ranks: ranks, PerRank: 1, DriverFloor: floor}
}

// Multi-node and PD placement judge every rank's node by the image's driver
// floor like the pool does: a node below the platform image's floor never
// joins a group, and the refusal counts and names it.
func TestUnitGroupsLeaveOutNodesBelowAHardDriverFloor(t *testing.T) {
	hard := &deploy.DriverFloor{Image: floorRunner, Framework: "cuda", FrameworkVersion: "13.0", Minimum: 580, Hard: true}
	groups, counts := SuggestUnitGroups(driverSuggestFacts(hard, 1, "550.144.03", "580.126.09"))
	if len(groups) != 1 || len(groups[0].Nodes) != 1 || groups[0].Nodes[0].Node.GPUDriver != "580.126.09" || counts.ImageDriverTooOld != 1 {
		t.Fatalf("groups %+v counts %+v, want the 580 node alone and one left out", groups, counts)
	}
	_, counts = SuggestUnitGroups(driverSuggestFacts(hard, 2, "550.144.03", "580.126.09"))
	err := UnitPlacementNone(counts)
	var refusal *messages.ProductError
	if !errors.As(err, &refusal) || refusal.Params()["image_driver_too_old"] != 1 || refusal.Params()["minimum_driver"] != 580 {
		t.Fatalf("refusal = %v (params %v), want the driver count and floor", err, refusal.Params())
	}
	if names, _ := refusal.Params()["image_driver_too_old_nodes"].([]string); len(names) != 1 || names[0] != "550.144.03" {
		t.Fatalf("named nodes = %v", refusal.Params()["image_driver_too_old_nodes"])
	}
}

func TestUnitGroupsFallBackBelowAnAdvisoryDriverFloor(t *testing.T) {
	advisory := &deploy.DriverFloor{Image: floorRunner, Framework: "cuda", FrameworkVersion: "13.0", Minimum: 580}
	groups, counts := SuggestUnitGroups(driverSuggestFacts(advisory, 1, "550.144.03", "580.126.09"))
	if len(groups) != 1 || len(groups[0].Nodes) != 1 || groups[0].Nodes[0].Node.GPUDriver != "580.126.09" || counts.ImageDriverTooOld != 1 {
		t.Fatalf("with a compatible node: groups %+v counts %+v", groups, counts)
	}
	groups, counts = SuggestUnitGroups(driverSuggestFacts(advisory, 2, "550.144.03", "470.82.01"))
	if len(groups) != 1 || len(groups[0].Nodes) != 2 || counts.ImageDriverTooOld != 0 {
		t.Fatalf("no compatible node: groups %+v counts %+v, want the fallback group", groups, counts)
	}
}

// A node that meets a user image's floor but has no free card is waited for,
// not fallen back from: capacity does not decide the fallback, on either path.
func TestABusyNodeThatMeetsAnAdvisoryFloorIsWaitedFor(t *testing.T) {
	advisory := &deploy.DriverFloor{Image: floorRunner, Framework: "cuda", FrameworkVersion: "13.0", Minimum: 580}
	facts := driverSuggestFacts(advisory, 1, "550.144.03", "580.126.09")
	facts.Held = map[uint]map[int]bool{2: {0: true}} // the 580 node's card is taken
	groups, counts := SuggestUnitGroups(facts)
	if len(groups) != 0 || counts.ImageDriverTooOld != 1 || counts.Busy != 1 {
		t.Fatalf("units: groups %+v counts %+v, want none (wait for the 580 node)", groups, counts)
	}

	nodes := driverPoolNodes("550.144.03", "580.126.09")
	pool := BuildPool(PoolFacts{Nodes: nodes, Held: map[uint]map[int]bool{2: {0: true}}, Need: 1, DriverFloor: floorOnce(advisory, new(int))})
	status := poolStatuses(pool)
	if status["550.144.03"] != PoolUnmet || status["580.126.09"] != PoolBusy || pool.DriverFallback != nil {
		t.Fatalf("pool: %v fallback %+v, want the busy 580 node waited for", status, pool.DriverFallback)
	}
}

func TestUnitGroupsNameTheNodesBelowTheFloorInOrder(t *testing.T) {
	hard := &deploy.DriverFloor{Image: floorRunner, Framework: "cuda", FrameworkVersion: "13.0", Minimum: 580}
	hard.Hard = true
	_, counts := SuggestUnitGroups(driverSuggestFacts(hard, 1, "550.3", "550.1", "550.2"))
	if got := counts.ImageDriverTooOldNodes; len(got) != 3 || got[0] != "550.1" || got[1] != "550.2" || got[2] != "550.3" {
		t.Fatalf("names = %v, want sorted", got)
	}
}
