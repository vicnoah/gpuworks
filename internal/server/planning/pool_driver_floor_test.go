package planning

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func driverPoolNodes(drivers ...string) []store.Node {
	nodes := make([]store.Node, 0, len(drivers))
	for i, driver := range drivers {
		nodes = append(nodes, store.Node{ID: uint(i + 1), UUID: driver, Name: driver, GPUVendor: "nvidia", Framework: "cuda", GPUDriver: driver,
			GPUs: []store.GPU{{Index: 0, Name: "H100"}}})
	}
	return nodes
}

func poolStatuses(pool *Pool) map[string]PoolStatus {
	out := map[string]PoolStatus{}
	for _, entry := range pool.Entries {
		out[entry.Node.UUID] = entry.Status
	}
	return out
}

func floorOnce(floor *deploy.DriverFloor, calls *int) func() *deploy.DriverFloor {
	return func() *deploy.DriverFloor { *calls++; return floor }
}

// The platform's own CUDA image: a node below the floor is never a candidate,
// and with no other node the pool says so with the node's own refusal.
func TestPoolLeavesOutNodesBelowAHardDriverFloor(t *testing.T) {
	hard := &deploy.DriverFloor{Image: floorRunner, Framework: "cuda", FrameworkVersion: "13.0", Minimum: 580, Hard: true}
	calls := 0
	pool := BuildPool(PoolFacts{Nodes: driverPoolNodes("550.144.03", "580.126.09", ""), Need: 1, DriverFloor: floorOnce(hard, &calls)})
	status := poolStatuses(pool)
	if status["550.144.03"] != PoolUnmet || status["580.126.09"] != PoolRoom || status[""] != PoolRoom {
		t.Fatalf("statuses = %v; want the 550 node unmet, the 580 and unknown-driver nodes candidates", status)
	}
	if calls != 1 {
		t.Fatalf("the floor was asked %d times, want once per pool", calls)
	}
	for _, entry := range pool.Entries {
		if entry.Node.UUID == "550.144.03" && (entry.Reason == nil || entry.Reason.Code != scheduler.ReasonImageDriverTooOld || entry.UnmetKey != PoolUnmetDriver) {
			t.Fatalf("550 entry = %+v", entry)
		}
	}
	if pool.UnmetByKey[PoolUnmetDriver] != 1 || pool.DriverFallback != nil {
		t.Fatalf("unmet by key %v, fallback %+v", pool.UnmetByKey, pool.DriverFallback)
	}

	only := BuildPool(PoolFacts{Nodes: driverPoolNodes("550.144.03"), Need: 1, DriverFloor: floorOnce(hard, new(int))})
	if len(only.Ranked) != 0 || only.DriverRefusal == nil || only.DriverRefusal.Code != scheduler.ReasonImageDriverTooOld || only.DriverRefusal.Params["node"] != "550.144.03" {
		t.Fatalf("pinned to a 550 node: ranked %d, refusal %+v", len(only.Ranked), only.DriverRefusal)
	}
}

// A user's image keeps a node below its floor out while another node can take
// the replica, and falls back to it, saying so, when none can.
func TestPoolFallsBackToNodesBelowAnAdvisoryDriverFloor(t *testing.T) {
	advisory := &deploy.DriverFloor{Image: floorRunner, Framework: "cuda", FrameworkVersion: "13.0", Minimum: 580}
	pool := BuildPool(PoolFacts{Nodes: driverPoolNodes("550.144.03", "580.126.09"), Need: 1, DriverFloor: floorOnce(advisory, new(int))})
	if status := poolStatuses(pool); status["550.144.03"] != PoolUnmet || status["580.126.09"] != PoolRoom || pool.DriverFallback != nil {
		t.Fatalf("with a compatible node: %v, fallback %+v", status, pool.DriverFallback)
	}
	only := BuildPool(PoolFacts{Nodes: driverPoolNodes("550.144.03", "470.82.01"), Need: 1, DriverFloor: floorOnce(advisory, new(int))})
	if status := poolStatuses(only); status["550.144.03"] != PoolRoom || status["470.82.01"] != PoolRoom || only.DriverFallback != advisory || only.DriverRefusal != nil {
		t.Fatalf("no compatible node: %v, fallback %+v, refusal %+v", status, only.DriverFallback, only.DriverRefusal)
	}
}

// The floor is read only when a node gets as far as needing it: a pool of
// offline or unmet nodes, or one without a floor rule, never asks.
func TestPoolAsksForTheDriverFloorOnlyWhenANodeNeedsIt(t *testing.T) {
	calls := 0
	floor := floorOnce(&deploy.DriverFloor{Minimum: 580, FrameworkVersion: "13.0", Hard: true}, &calls)
	BuildPool(PoolFacts{Nodes: driverPoolNodes("550.144.03"), Need: 1, Online: func(string) bool { return false }, DriverFloor: floor})
	if calls != 0 {
		t.Fatalf("an offline pool asked for the floor %d times", calls)
	}
	pool := BuildPool(PoolFacts{Nodes: driverPoolNodes("550.144.03"), Need: 1})
	if len(pool.Ranked) != 1 {
		t.Fatalf("no floor rule: ranked %d", len(pool.Ranked))
	}
}
