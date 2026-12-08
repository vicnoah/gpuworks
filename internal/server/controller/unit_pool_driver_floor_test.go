package controller

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/store"
)

const driverFloorRunner = "gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4"

// driverFloorPool is poolFixture with the nodes' NVIDIA drivers set, and the
// CUDA 13 runner registered in the catalog under source.
func driverFloorPool(t *testing.T, name, source string, drivers ...string) (*store.Store, *distributedTestHub, []*store.Node, *store.Model) {
	t.Helper()
	st, hub, nodes, model := poolFixture(t, name, len(drivers), 1)
	for i, driver := range drivers {
		if err := st.DB().Model(&store.Node{}).Where("id = ?", nodes[i].ID).Update("gpu_driver", driver).Error; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.UpsertImage(&store.Image{Engine: "vllm", EngineVersion: "0.30.0", Framework: "cuda", FrameworkVersion: "13.0", Arch: "multi",
		ImageRef: driverFloorRunner, Source: source, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return st, hub, nodes, model
}

func driverFloorDeployment(t *testing.T, st *store.Store, model *store.Model, nodeID uint, reqs map[string][]string) *store.Deployment {
	t.Helper()
	dep, err := createTestDeploymentWithRequirements(t, st, &store.Deployment{
		Name: model.Name, ModelID: model.ID, NodeID: nodeID, ServedName: model.Name, Engine: "vllm", Image: driverFloorRunner,
		Placement: `{"tp":1}`, QuickParams: `{"max_model_len":512}`, Replicas: 1, PlacementStrategy: store.PlacementSpread,
	}, reqs)
	if err != nil {
		t.Fatal(err)
	}
	return dep
}

// countImageReads counts the queries on the image catalog from now on.
func countImageReads(t *testing.T, st *store.Store) *atomic.Int64 {
	t.Helper()
	var reads atomic.Int64
	if err := st.DB().Callback().Query().Before("gorm:query").Register("test:count_image_reads", func(db *gorm.DB) {
		if strings.Contains(db.Statement.Table, "image") {
			reads.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	return &reads
}

// GWKS-608: a deployment pinned to a node whose driver is below the floor of
// the platform's CUDA 13 runner is not launched there to pull and fail; it
// waits, and its status names the node's driver and the floor.
func TestPinnedDeploymentWaitsOnANodeBelowTheDriverFloor(t *testing.T) {
	st, hub, nodes, model := driverFloorPool(t, "driver_floor_pinned", "official", "550.144.03")
	dep := driverFloorDeployment(t, st, model, nodes[0].ID, map[string][]string{"gpuworks.ai/node": {nodes[0].UUID}})
	if err := New(st, hub, nil).reconcileDeployment(context.Background(), dep.ID); err != nil {
		t.Fatal(err)
	}
	if got := replicaNodes(t, st, dep.ID); len(got) != 0 {
		t.Fatalf("replicas = %v, want none on a 550 node", got)
	}
	event, found, err := st.LatestScheduleEvent(dep.ID)
	if err != nil || !found {
		t.Fatalf("no schedule event: %v", err)
	}
	for _, want := range []string{`"code":"image_driver_too_old"`, `"driver":"550.144.03"`, `"minimum_driver":580`, `"node":"` + nodes[0].UUID + `"`} {
		if !strings.Contains(event.Data, want) {
			t.Fatalf("event %s lacks %s", event.Data, want)
		}
	}
}

// An automatically placed deployment goes to the node whose driver meets the
// floor; once its replica runs, a steady reconcile reads no catalog row.
func TestPoolPlacesOnANodeThatMeetsTheDriverFloor(t *testing.T) {
	st, hub, nodes, model := driverFloorPool(t, "driver_floor_auto", "official", "550.144.03", "580.126.09")
	dep := driverFloorDeployment(t, st, model, nodes[0].ID, nil)
	c := New(st, hub, nil)
	reads := countImageReads(t, st)
	if err := c.reconcileDeployment(context.Background(), dep.ID); err != nil {
		t.Fatal(err)
	}
	if got := replicaNodes(t, st, dep.ID); len(got) != 1 || got[nodes[1].ID] != 1 {
		t.Fatalf("replicas = %v, want one on the 580 node %d", got, nodes[1].ID)
	}
	if reads.Load() == 0 {
		t.Fatal("placing the replica read no catalog row: the counter sees nothing")
	}
	reads.Store(0)
	if err := c.reconcileDeployment(context.Background(), dep.ID); err != nil {
		t.Fatal(err)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("a steady reconcile read the image catalog %d times, want 0", n)
	}
}

// A user's CUDA image with no node meeting its floor is placed anyway, and
// the deployment's timeline says it runs below the floor.
func TestPoolFallsBackBelowAUserImageDriverFloorAndSaysSo(t *testing.T) {
	st, hub, nodes, model := driverFloorPool(t, "driver_floor_user", "custom", "550.144.03")
	dep := driverFloorDeployment(t, st, model, nodes[0].ID, nil)
	if err := New(st, hub, nil).reconcileDeployment(context.Background(), dep.ID); err != nil {
		t.Fatal(err)
	}
	if got := replicaNodes(t, st, dep.ID); len(got) != 1 {
		t.Fatalf("replicas = %v, want the fallback placement", got)
	}
	codes := deploymentEventCodesOf(t, st, dep.ID)
	if !codes[store.EventDeploymentDriverBelowFloor] {
		t.Fatalf("event codes = %v, want %s", codes, store.EventDeploymentDriverBelowFloor)
	}
}

func deploymentEventCodesOf(t *testing.T, st *store.Store, depID uint) map[string]bool {
	t.Helper()
	var events []store.InstanceEvent
	if err := st.DB().Where("deployment_id = ?", depID).Find(&events).Error; err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, event := range events {
		out[event.Code] = true
	}
	return out
}

func setDriver(t *testing.T, st *store.Store, nodeID uint, driver string) {
	t.Helper()
	if err := st.DB().Model(&store.Node{}).Where("id = ?", nodeID).Updates(map[string]any{"gpu_driver": driver, "gpu_vendor": "nvidia", "framework": "cuda"}).Error; err != nil {
		t.Fatal(err)
	}
}

func registerRunner(t *testing.T, st *store.Store, source string) {
	t.Helper()
	if _, err := st.UpsertImage(&store.Image{Engine: "vllm", EngineVersion: "0.30.0", Framework: "cuda", FrameworkVersion: "13.0", Arch: "multi",
		ImageRef: driverFloorRunner, Source: source, Enabled: true}); err != nil {
		t.Fatal(err)
	}
}

// A multi-node replica whose ranks name their nodes is judged rank by rank:
// a follower on a 550 node keeps the whole unit waiting with that node's
// driver, and nothing is pushed to either node.
func TestNamedRanksWaitOnANodeBelowTheDriverFloor(t *testing.T) {
	st, dep, nodes, hub := twoNodeGangFixture(t, "driver_floor_gang")
	registerRunner(t, st, "official")
	setDriver(t, st, nodes[0].ID, "580.126.09")
	setDriver(t, st, nodes[1].ID, "550.144.03")
	if err := st.DB().Model(&store.Deployment{}).Where("id = ?", dep.ID).Update("image", driverFloorRunner).Error; err != nil {
		t.Fatal(err)
	}
	if err := New(st, hub, nil).reconcileDeployment(context.Background(), dep.ID); err != nil {
		t.Fatal(err)
	}
	if n := len(activeInstances(t, st, dep.ID)); n != 0 {
		t.Fatalf("%d instances started, want none", n)
	}
	for _, node := range nodes {
		if len(hub.updates[node.UUID]) != 0 {
			t.Fatalf("pushed to %s", node.UUID)
		}
	}
	event, found, err := st.LatestScheduleEvent(dep.ID)
	if err != nil || !found || !strings.Contains(event.Data, `"code":"image_driver_too_old"`) || !strings.Contains(event.Data, `"driver":"550.144.03"`) {
		t.Fatalf("event = %+v found=%v err=%v", event, found, err)
	}
}

// A replica recovered in place on its held node is a launch on that node
// too: below the platform image's floor it is not recovered there.
func TestARecoveryInPlaceIsJudgedByTheDriverFloor(t *testing.T) {
	st, hub, nodes, dep, first := pinnedOnHeldNode(t, "driver_floor_recover")
	registerRunner(t, st, "official")
	if err := st.DB().Model(&store.Deployment{}).Where("id = ?", dep.ID).Update("image", driverFloorRunner).Error; err != nil {
		t.Fatal(err)
	}
	setDriver(t, st, nodes[0].ID, "550.144.03")
	c := New(st, hub, nil)
	c.Retries().Set(0, 3)
	failInstance(t, st, first.UUID)
	if err := c.reconcileDeployment(context.Background(), dep.ID); err != nil {
		t.Fatal(err)
	}
	// The failed attempt's removal may be pushed; no new attempt is created.
	all, err := st.InstancesForDeployment(dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, inst := range all {
		if inst.UUID != first.UUID {
			t.Fatalf("recovered as %s on node %d below the floor", inst.UUID, inst.NodeID)
		}
	}
	event, found, err := st.LatestScheduleEvent(dep.ID)
	if err != nil || !found || !strings.Contains(event.Data, `"code":"image_driver_too_old"`) {
		t.Fatalf("event = %+v found=%v err=%v", event, found, err)
	}
}
