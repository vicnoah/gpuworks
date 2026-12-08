package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/nodelabel"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// recoveryHold holds the named nodes out of scheduling, the way an
// extension's scheduling holder does.
type recoveryHold struct{ held map[string]bool }

func (recoveryHold) Source() store.SchedulingSource { return "testhold" }

func (h recoveryHold) Hold(f store.NodeHoldFacts) store.NodeHold {
	if !h.held[f.UUID] {
		return store.NodeHold{}
	}
	return store.NodeHold{Code: "TEST_HOLD"}
}

func holdNodes(t *testing.T, st *store.Store, uuids ...string) {
	t.Helper()
	held := map[string]bool{}
	for _, uuid := range uuids {
		held[uuid] = true
	}
	if err := st.AddSchedulingHolder(recoveryHold{held: held}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ApplySchedulingHolds(); err != nil {
		t.Fatal(err)
	}
	for _, uuid := range uuids {
		n, err := st.NodeByUUID(uuid)
		if err != nil || n.Scheduling != store.NodeCordoned || n.SchedulingBy != "testhold" {
			t.Fatalf("node %s = %+v, %v; want held", uuid, n, err)
		}
	}
}

// pinnedOnHeldNode is a one-replica deployment pinned to node 0 of two,
// running there, its node then held.
func pinnedOnHeldNode(t *testing.T, name string) (*store.Store, *distributedTestHub, []*store.Node, *store.Deployment, store.Instance) {
	t.Helper()
	st, hub, nodes, model := poolFixture(t, name, 2, 2)
	dep := poolDeployment(t, st, model, nodes[0].ID, 1, store.PlacementSpread, map[string][]string{nodelabel.KeyNode: {nodes[0].UUID}})
	c := New(st, hub, nil)
	if err := c.reconcileDeployment(context.Background(), dep.ID); err != nil {
		t.Fatal(err)
	}
	running := activeInstances(t, st, dep.ID)
	if len(running) != 1 || running[0].NodeID != nodes[0].ID {
		t.Fatalf("placed %+v", running)
	}
	setRunning(t, st, running[0].UUID)
	holdNodes(t, st, nodes[0].UUID)
	return st, hub, nodes, dep, running[0]
}

func failInstance(t *testing.T, st *store.Store, uuid string) {
	t.Helper()
	if err := st.SetInstanceFailed(uuid, proto.RuntimeFailure{Code: proto.ErrorContainerExited}, "container exited while running (code 1)"); err != nil {
		t.Fatal(err)
	}
}

// A pinned replica on a held node whose engine exits is recreated on that
// node, on the cards it had: a hold stops new scheduling, not the recovery of
// what the node runs. A push that fails leaves nothing launched, and the next
// pass recovers it. Adding a replica afterwards is new scheduling and waits.
//
//	go test ./internal/server/controller -run TestAPinnedReplicaOnAHeldNodeIsRecoveredInPlace
func TestAPinnedReplicaOnAHeldNodeIsRecoveredInPlace(t *testing.T) {
	st, hub, nodes, dep, first := pinnedOnHeldNode(t, "recover_pinned")
	c := New(st, hub, nil)
	c.Retries().Set(0, 3)
	ctx := context.Background()
	failInstance(t, st, first.UUID)

	// The failed attempt's container cannot be removed yet: nothing starts.
	hub.pushFails = map[string]error{nodes[0].UUID: errors.New("agent unreachable")}
	if err := c.reconcileDeployment(ctx, dep.ID); err == nil {
		t.Fatal("a failed removal push was not reported")
	}
	if got := activeInstances(t, st, dep.ID); len(got) != 0 {
		t.Fatalf("launched %+v before the failed attempt was removed", got)
	}
	hub.pushFails = nil
	if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
		t.Fatal(err)
	}
	got := activeInstances(t, st, dep.ID)
	if len(got) != 1 || got[0].NodeID != nodes[0].ID || got[0].UUID == first.UUID {
		t.Fatalf("after the crash replicas = %+v, want a new instance on held %s", got, nodes[0].UUID)
	}
	if got[0].GPUIndexes != first.GPUIndexes {
		t.Fatalf("recovered on cards %s, want its own %s", got[0].GPUIndexes, first.GPUIndexes)
	}
	setRunning(t, st, got[0].UUID)

	// A second replica is new scheduling: the held node refuses it.
	if err := st.DB().Model(&store.Deployment{}).Where("id = ?", dep.ID).Update("replicas", 2).Error; err != nil {
		t.Fatal(err)
	}
	if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
		t.Fatal(err)
	}
	if after := activeInstances(t, st, dep.ID); len(after) != 1 {
		t.Fatalf("a scale-up on a held node placed %+v", after)
	}
}

// Every node failing at once (a reboot) recovers each replica it ran, and
// no more: one launch per failure.
func TestEveryReplicaOfARebootedHeldNodeIsRecoveredOnce(t *testing.T) {
	st, hub, nodes, model := poolFixture(t, "recover_reboot", 1, 2)
	dep := poolDeployment(t, st, model, nodes[0].ID, 2, store.PlacementBinpack, map[string][]string{nodelabel.KeyNode: {nodes[0].UUID}})
	c := New(st, hub, nil)
	c.Retries().Set(0, 3)
	ctx := context.Background()
	if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
		t.Fatal(err)
	}
	before := activeInstances(t, st, dep.ID)
	if len(before) != 2 {
		t.Fatalf("placed %+v", before)
	}
	holdNodes(t, st, nodes[0].UUID)
	for _, inst := range before {
		failInstance(t, st, inst.UUID)
	}
	for pass := 0; pass < 3; pass++ {
		if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
			t.Fatal(err)
		}
	}
	after := activeInstances(t, st, dep.ID)
	if len(after) != 2 {
		t.Fatalf("after the reboot replicas = %+v, want both recovered", after)
	}
	cards := map[string]bool{}
	for _, inst := range after {
		if inst.NodeID != nodes[0].ID {
			t.Fatalf("recovered on node %d, want %d", inst.NodeID, nodes[0].ID)
		}
		cards[inst.GPUIndexes] = true
	}
	if len(cards) != 2 {
		t.Fatalf("both replicas on the same cards: %+v", after)
	}
}

// An operator's cordon or drain over a hold stops recovery: draining means
// emptying the node, and an operator lifts a cordon to let work back.
func TestAnOperatorCordonOrDrainStopsRecovery(t *testing.T) {
	for _, scheduling := range []store.NodeScheduling{store.NodeCordoned, store.NodeDraining} {
		t.Run(string(scheduling), func(t *testing.T) {
			st, hub, nodes, dep, first := pinnedOnHeldNode(t, "recover_operator_"+string(scheduling))
			if _, err := st.SetNodeScheduling(nodes[0].UUID, scheduling); err != nil {
				t.Fatal(err)
			}
			c := New(st, hub, nil)
			c.Retries().Set(0, 3)
			failInstance(t, st, first.UUID)
			for pass := 0; pass < 2; pass++ {
				if err := c.reconcileDeployment(context.Background(), dep.ID); err != nil {
					t.Fatal(err)
				}
			}
			if got := activeInstances(t, st, dep.ID); len(got) != 0 {
				t.Fatalf("recovered %+v on a node an operator set %s", got, scheduling)
			}
		})
	}
}

// A replica that cannot come back on its own node is placed as a new one:
// with its node offline, another held node does not take it.
func TestARecoveryThatNeedsAnotherNodeIsNewScheduling(t *testing.T) {
	st, hub, nodes, model := poolFixture(t, "recover_elsewhere", 2, 1)
	dep := poolDeployment(t, st, model, nodes[0].ID, 1, store.PlacementSpread, nil)
	c := New(st, hub, nil)
	c.Retries().Set(0, 3)
	ctx := context.Background()
	if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
		t.Fatal(err)
	}
	placed := activeInstances(t, st, dep.ID)
	if len(placed) != 1 {
		t.Fatalf("placed %+v", placed)
	}
	holdNodes(t, st, nodes[0].UUID, nodes[1].UUID)
	failInstance(t, st, placed[0].UUID)
	home, _ := st.NodeByID(placed[0].NodeID)
	hub.online[home.UUID] = false
	for pass := 0; pass < 2; pass++ {
		if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := activeInstances(t, st, dep.ID); len(got) != 0 {
		t.Fatalf("a recovery away from its offline node landed on held %+v", got)
	}
	event, found, err := st.LatestScheduleEvent(dep.ID)
	if err != nil || !found || !strings.Contains(event.Data, `"cordoned":2`) {
		t.Fatalf("event = %+v found=%v err=%v, want both held nodes counted as cordoned", event, found, err)
	}
}

// A rank that names its node starts there on a held node only as a
// recovery, and only on the node it ran on: the same unit without one waits,
// a recovery does not take a held node its rank ran elsewhere than, nor one
// of several candidates it is not known to have run on, and an operator's
// cordon over the hold stops even the recovery.
//
//	go test ./internal/server/controller -run TestANamedRankOnAHeldNodeStartsOnlyAsARecovery
func TestANamedRankOnAHeldNodeStartsOnlyAsARecovery(t *testing.T) {
	st, hub, nodes, model := poolFixture(t, "recover_named", 3, 1)
	dep := poolDeployment(t, st, model, nodes[0].ID, 1, store.PlacementSpread, nil)
	holdNodes(t, st, nodes[1].UUID, nodes[2].UUID)
	held, _ := st.NodeByUUID(nodes[1].UUID)
	other, _ := st.NodeByUUID(nodes[2].UUID)
	c := New(st, hub, nil)
	deployment := &unitDeployment{dep: dep, nodes: map[string]*store.Node{nodes[0].UUID: nodes[0], held.UUID: held, other.UUID: other}}
	unit := planning.Unit{Ranks: []planning.UnitRank{{Nodes: []string{nodes[0].UUID}}, {Nodes: []string{held.UUID}}}}
	ctx := context.Background()
	recovery := func(ranks map[int]string) *replicaRecovery {
		return &replicaRecovery{node: nodes[0].ID, ranks: ranks}
	}
	if picked, ok := c.unitNodes(ctx, dep, deployment, model, unit, nil); ok {
		t.Fatalf("a new rank was placed on held %s: %v", held.UUID, picked)
	}
	for _, ranks := range []map[int]string{{0: nodes[0].UUID, 1: held.UUID}, {0: nodes[0].UUID}} {
		picked, ok := c.unitNodes(ctx, dep, deployment, model, unit, recovery(ranks))
		if !ok || len(picked) != 2 || picked[1].UUID != held.UUID {
			t.Fatalf("recovery of %v picked %v ok=%v, want both ranks on their own nodes", ranks, picked, ok)
		}
	}
	if picked, ok := c.unitNodes(ctx, dep, deployment, model, unit, recovery(map[int]string{0: nodes[0].UUID, 1: other.UUID})); ok {
		t.Fatalf("a rank that ran on %s was recovered on held %s: %v", other.UUID, held.UUID, picked)
	}
	// A rank with several candidates is recovered only on the one it ran on.
	either := planning.Unit{Ranks: []planning.UnitRank{{Nodes: []string{nodes[0].UUID}}, {Nodes: []string{held.UUID, other.UUID}}}}
	if picked, ok := c.unitNodes(ctx, dep, deployment, model, either, recovery(map[int]string{0: nodes[0].UUID})); ok {
		t.Fatalf("a rank not known to have run on held %s was recovered there: %v", held.UUID, picked)
	}
	if picked, ok := c.unitNodes(ctx, dep, deployment, model, either, recovery(map[int]string{0: nodes[0].UUID, 1: held.UUID})); !ok || picked[1].UUID != held.UUID {
		t.Fatalf("recovery picked %v ok=%v, want rank 1 on %s, where it ran", picked, ok, held.UUID)
	}
	cordoned, err := st.SetNodeScheduling(held.UUID, store.NodeCordoned)
	if err != nil {
		t.Fatal(err)
	}
	deployment.nodes[held.UUID] = cordoned
	if picked, ok := c.unitNodes(ctx, dep, deployment, model, unit, recovery(map[int]string{0: nodes[0].UUID, 1: held.UUID})); ok {
		t.Fatalf("a recovery was placed on %s an operator cordoned: %v", held.UUID, picked)
	}
}

// A rank whose candidates are all held is recovered on the one it ran on,
// whichever place that candidate has in its list: a held candidate before
// it is passed over, not taken for the refusal. A rank that ran on none of
// its candidates is refused as cordoned.
//
//	go test ./internal/server/controller -run TestARecoveryPassesOverAHeldCandidateItDidNotRunOn
func TestARecoveryPassesOverAHeldCandidateItDidNotRunOn(t *testing.T) {
	st, hub, nodes, model := poolFixture(t, "recover_candidates", 3, 1)
	dep := poolDeployment(t, st, model, nodes[0].ID, 1, store.PlacementSpread, nil)
	holdNodes(t, st, nodes[1].UUID, nodes[2].UUID)
	first, _ := st.NodeByUUID(nodes[1].UUID)
	second, _ := st.NodeByUUID(nodes[2].UUID)
	c := New(st, hub, nil)
	deployment := &unitDeployment{dep: dep, nodes: map[string]*store.Node{nodes[0].UUID: nodes[0], first.UUID: first, second.UUID: second}}
	unit := planning.Unit{Ranks: []planning.UnitRank{{Nodes: []string{nodes[0].UUID}}, {Nodes: []string{first.UUID, second.UUID}}}}
	ctx := context.Background()
	rec := &replicaRecovery{node: nodes[0].ID, ranks: map[int]string{0: nodes[0].UUID, 1: second.UUID}}
	picked, ok := c.unitNodes(ctx, dep, deployment, model, unit, rec)
	if !ok || len(picked) != 2 || picked[1].UUID != second.UUID {
		t.Fatalf("recovery picked %v ok=%v, want rank 1 on %s, where it ran", picked, ok, second.UUID)
	}
	rec.ranks[1] = "elsewhere"
	if picked, ok := c.unitNodes(ctx, dep, deployment, model, unit, rec); ok {
		t.Fatalf("a rank that ran on none of its held candidates was placed: %v", picked)
	}
	event, found, err := st.LatestScheduleEvent(dep.ID)
	if err != nil || !found || !strings.Contains(event.Data, scheduler.ReasonNodeCordoned) || !strings.Contains(event.Data, first.DisplayName()) {
		t.Fatalf("latest scheduling event = %+v found=%v err=%v, want %s naming %s", event, found, err, scheduler.ReasonNodeCordoned, first.DisplayName())
	}
}

// A failed leader is recovered on the nodes its own generation ran on, by
// rank: its node and its followers', not another generation's.
func TestAFailedGenerationIsRecoveredOnItsOwnNodes(t *testing.T) {
	deployment := &unitDeployment{
		nodeUUIDs: map[uint]string{1: "lead", 2: "follow", 3: "elsewhere"},
		insts: []store.Instance{
			{UUID: "l", NodeID: 1, DistGroup: "g-1", DistAttempt: 1, GPUIndexes: "[0,1]"},
			{UUID: "f", NodeID: 2, DistGroup: "g-1", DistAttempt: 1, Headless: true, NodeRank: 1},
			{UUID: "o", NodeID: 3, DistGroup: "g-2", DistAttempt: 1, Headless: true, NodeRank: 1},
		},
	}
	rec := failedGeneration(deployment, deployment.insts[0])
	if rec.node != 1 || len(rec.gpus) != 2 || len(rec.ranks) != 2 || rec.ranks[0] != "lead" || rec.ranks[1] != "follow" {
		t.Fatalf("recovery = %+v, want node 1 on cards [0 1], ranks lead and follow", rec)
	}
}

// A unit node replacement moved back to its returning held node starts
// there: the move's undoing is remembered until the unit runs on it.
func TestAUnitMovedBackToAHeldNodeIsARecovery(t *testing.T) {
	c := New(nil, &distributedTestHub{online: map[string]bool{}}, nil)
	dep := &store.Deployment{ID: 7}
	unit := planning.PDUnit{NodeUUID: "home", Followers: []planning.PDRank{{NodeUUID: "b"}}}
	c.failover.set(dep.ID, []failoverMove{{Unit: 0, Rank: 0, From: "home", To: "spare", unitAfter: unit, returned: true, undone: returnedLaunchOf(dep, unit)}})
	deployment := &unitDeployment{dep: dep}
	slot := planning.UnitSlot{Unit: planning.Unit{Index: 0, Ranks: []planning.UnitRank{{Nodes: []string{"home"}}, {Nodes: []string{"b"}}}}, Key: "k"}
	if rec := c.recoveryOf(deployment, slot, nil); rec == nil {
		t.Fatal("a unit moved back to its node is not a recovery")
	}
	// A write of the row that leaves what the unit starts with as it was
	// leaves the recovery; an edit of what it starts with ends it.
	written := *dep
	written.UpdatedAt, written.RoutingPolicy = time.Now(), "prefix_affinity"
	if rec := c.recoveryOf(&unitDeployment{dep: &written}, slot, nil); rec == nil {
		t.Fatal("a deployment written since its undoing, its launch as it was, no longer recovers it")
	}
	written.Image = "registry.example.com/vllm:next"
	if rec := c.recoveryOf(&unitDeployment{dep: &written}, slot, nil); rec != nil {
		t.Fatalf("a deployment edited since its undoing still recovers it: %+v", rec)
	}
	other := planning.UnitSlot{Unit: planning.Unit{Index: 1, Ranks: slot.Unit.Ranks}, Key: "k2"}
	if rec := c.recoveryOf(deployment, other, nil); rec != nil {
		t.Fatalf("another unit read as a recovery: %+v", rec)
	}
	c.failover.forgetMoves(dep.ID)
	if rec := c.recoveryOf(&unitDeployment{dep: dep}, slot, nil); rec != nil {
		t.Fatalf("a forgotten move still reads as a recovery: %+v", rec)
	}
}

// A unit node replacement took back to its returning node starts there
// although a scheduling holder holds that node, and still does after a
// server restart: the undoing is read back from NODE_REPLACE_REVERTED.
func TestAUnitTakenBackByAHeldNodeStartsThere(t *testing.T) {
	f := newFailoverFixture(t, "recover_returned", 3)
	dep := movedOff(t, f, "recover_returned")
	holdNodes(t, f.st, f.nodes[1].UUID)
	f.restore(t, f.nodes[1])
	f.reconcile(t, dep.ID)
	if got := failoverUnits(t, f.st, dep.ID); got[0][1] != f.nodes[1].UUID {
		t.Fatalf("the returning node did not take its rank back: %v", got)
	}
	f.restartController()
	f.settle(t, dep.ID, 8)
	if to := f.c.failover.returnedTo(deploymentRow(t, f.st, dep.ID), "", 0); len(to) != 1 || to[1] != f.nodes[1].UUID {
		t.Fatalf("the restarted controller read the undoing back as %v, want %s", to, f.nodes[1].UUID)
	}
	insts, err := f.st.InstancesForDeployment(dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	on := 0
	for _, inst := range insts {
		if inst.NodeID == f.nodes[1].ID && inst.State != proto.InstFailed && inst.State != proto.InstStopped {
			on++
		}
	}
	if on == 0 {
		t.Fatalf("no rank started on held %s: %+v", f.nodes[1].UUID, insts)
	}
}

// setReplicas sets a deployment's replica count, as the replicas API does.
func setReplicas(t *testing.T, st *store.Store, depID uint, replicas int) {
	t.Helper()
	dep, err := st.GetDeployment(depID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ScaleDeploymentReplicas(depID, dep.Replicas, replicas, nil); err != nil {
		t.Fatal(err)
	}
}

// A failure whose replica a scale-down took away is not recovered later: the
// replica a scale-up adds is new scheduling, and a held node refuses it. The
// failed attempt is retired once the pass sees its replica gone, as the
// spent attempts of a unit the placement no longer has are.
//
//	go test ./internal/server/controller -run TestAScaleUpDoesNotRecoverAFailureAScaleDownLeftBehind
func TestAScaleUpDoesNotRecoverAFailureAScaleDownLeftBehind(t *testing.T) {
	st, hub, nodes, model := poolFixture(t, "recover_scaled_down", 2, 2)
	dep := poolDeployment(t, st, model, nodes[0].ID, 2, store.PlacementBinpack, map[string][]string{nodelabel.KeyNode: {nodes[0].UUID}})
	c := New(st, hub, nil)
	c.Retries().Set(0, 3)
	ctx := context.Background()
	if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
		t.Fatal(err)
	}
	placed := activeInstances(t, st, dep.ID)
	if len(placed) != 2 {
		t.Fatalf("placed %+v", placed)
	}
	for _, inst := range placed {
		if inst.NodeID != nodes[0].ID {
			t.Fatalf("placed on node %d, want %d", inst.NodeID, nodes[0].ID)
		}
		setRunning(t, st, inst.UUID)
	}
	holdNodes(t, st, nodes[0].UUID)
	failed := placed[1]
	failInstance(t, st, failed.UUID)

	setReplicas(t, st, dep.ID, 1)
	for pass := 0; pass < 2; pass++ {
		if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := activeInstances(t, st, dep.ID); len(got) != 1 || got[0].UUID != placed[0].UUID {
		t.Fatalf("after the scale-down replicas = %v, want only %s", instanceUUIDs(got), placed[0].UUID)
	}
	if row, err := st.InstanceByUUID(failed.UUID); err != nil || row.State != proto.InstRemoving {
		t.Fatalf("the failure the scale-down left = %+v, %v; want it retired", row, err)
	}

	setReplicas(t, st, dep.ID, 2)
	for pass := 0; pass < 2; pass++ {
		if err := c.reconcileDeployment(ctx, dep.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := activeInstances(t, st, dep.ID); len(got) != 1 {
		t.Fatalf("a scale-up after a scale-down placed %v on held %s, want only %s", instanceUUIDs(got), nodes[0].UUID, placed[0].UUID)
	}
}

// deploymentRow is the deployment as stored now.
func deploymentRow(t *testing.T, st *store.Store, id uint) *store.Deployment {
	t.Helper()
	dep, err := st.GetDeployment(id)
	if err != nil {
		t.Fatal(err)
	}
	return dep
}

func instanceUUIDs(insts []store.Instance) []string {
	out := make([]string, 0, len(insts))
	for _, inst := range insts {
		out = append(out, inst.UUID)
	}
	return out
}

// A unit node replacement took back to its returning node is a recovery
// only while the deployment runs: once it is stopped, starting it again is
// new scheduling, and a node held since refuses it, whether the controller
// kept running or restarted in between (the undoing is not read back from
// NODE_REPLACE_REVERTED after a stop).
//
//	go test ./internal/server/controller -run TestAStopEndsTheRecoveryOfAUnitTakenBack
func TestAStopEndsTheRecoveryOfAUnitTakenBack(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "recover_returned_stop"
		if restart {
			name += "_restart"
		}
		t.Run(name, func(t *testing.T) {
			f := newFailoverFixture(t, name, 3)
			dep := movedOff(t, f, name)
			f.restore(t, f.nodes[1])
			f.reconcile(t, dep.ID)
			if to := f.c.failover.returnedTo(deploymentRow(t, f.st, dep.ID), "", 0); len(to) != 1 || to[1] != f.nodes[1].UUID {
				t.Fatalf("the undoing is remembered as %v, want %s", to, f.nodes[1].UUID)
			}
			if err := f.st.SetDeploymentState(dep.ID, store.DeployStopped); err != nil {
				t.Fatal(err)
			}
			f.settle(t, dep.ID, 3)
			if got := activeInstances(t, f.st, dep.ID); len(got) != 0 {
				t.Fatalf("the stopped deployment still runs %v", instanceUUIDs(got))
			}
			holdNodes(t, f.st, f.nodes[1].UUID)
			if restart {
				f.restartController()
			}
			f.at = f.at.Add(time.Second)
			if state, err := f.st.StartDeployment(dep.ID); err != nil || state != store.DeployActive {
				t.Fatalf("start = %v, %v", state, err)
			}
			f.settle(t, dep.ID, 4)
			insts, err := f.st.InstancesForDeployment(dep.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, inst := range insts {
				if inst.NodeID == f.nodes[1].ID && proto.InstanceClaimsCards(inst.State, inst.Phase) {
					t.Fatalf("a started deployment placed %s on held %s", inst.UUID, f.nodes[1].UUID)
				}
			}
			event, found, err := f.st.LatestScheduleEvent(dep.ID)
			if err != nil || !found || !strings.Contains(event.Data, scheduler.ReasonNodeCordoned) {
				t.Fatalf("latest scheduling event = %+v found=%v err=%v, want %s", event, found, err, scheduler.ReasonNodeCordoned)
			}
		})
	}
}
