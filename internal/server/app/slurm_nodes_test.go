package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/slurmsweep"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func TestSlurmSweepRemovesOnlyNodesTheirClusterNoLongerLists(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c, err := st.CreateSlurmCluster(store.SlurmCluster{Name: "hpc"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	enroll := func(name, state string, seen time.Time) store.Node {
		n, _, err := st.EnrollSlurmNode(c.Token, "demo", name)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.DB().Model(&store.Node{}).Where("id = ?", n.ID).Updates(map[string]any{"state": state, "last_seen_at": seen}).Error; err != nil {
			t.Fatal(err)
		}
		return *n
	}
	enroll("peer", store.NodeStateOnline, now)
	gone := enroll("gone", store.NodeStateOffline, now.Add(-time.Hour))
	listed := enroll("rebooting", store.NodeStateOffline, now.Add(-time.Hour))
	recent := enroll("blip", store.NodeStateOffline, now)
	busy := enroll("busy", store.NodeStateOffline, now.Add(-time.Hour))
	// A GPU node whose Slurm GRES has no gpu (or that sits in a hidden
	// partition) is in the cluster all the same: its entry lists it by name.
	nogres := enroll("nogres", store.NodeStateOffline, now.Add(-time.Hour))
	if _, err := st.ReplaceSlurmGPUNodes(c.ID, []store.SlurmGPUNode{{Name: "peer", State: "idle", GPUs: 1}, {Name: "rebooting", State: "down", GPUs: 1}, {Name: "nogres", ListedOnly: true}}); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.Instance{TenantID: store.DefaultTenantID, NodeID: busy.ID, UUID: "inst-1", State: proto.InstRunning}).Error; err != nil {
		t.Fatal(err)
	}
	deleted := announcedNodeDeletions(t, st)
	var kicked []uint
	sweeper := slurmsweep.New(slog.New(slog.DiscardHandler), slurmSweepStore{st}, nil)
	sweep := func() { sweeper.Sweep(context.Background(), now.Add(-15*time.Minute)) }
	exists := func(n store.Node) bool {
		_, err := st.NodeByUUID(n.UUID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}
	// The first sweep only marks: a list that was one report short must not
	// remove a node the next report brings back.
	sweep()
	if kicked = deleted(); len(kicked) != 0 || !exists(gone) {
		t.Fatalf("first sweep removed %v", kicked)
	}
	sweep()
	if exists(gone) {
		t.Fatal("the node that left remains")
	}
	for _, n := range []store.Node{listed, recent, busy, nogres} {
		if !exists(n) {
			t.Fatalf("node %s was removed", n.SlurmNode)
		}
	}
	// Announced deleted, which is what forgets its session (node_forget.go).
	if kicked = append(kicked, deleted()...); len(kicked) != 1 || kicked[0] != gone.ID {
		t.Fatalf("announced deleted %v", kicked)
	}
	// A node that came back in the list between two sweeps loses its mark: it
	// takes two sweeps in a row that find it gone again.
	late := enroll("late", store.NodeStateOffline, now.Add(-time.Hour))
	sweep()
	if _, err := st.ReplaceSlurmGPUNodes(c.ID, []store.SlurmGPUNode{{Name: "peer", State: "idle", GPUs: 1}, {Name: "rebooting", State: "down", GPUs: 1}, {Name: "late", State: "idle", GPUs: 1}, {Name: "nogres", ListedOnly: true}}); err != nil {
		t.Fatal(err)
	}
	sweep()
	if _, err := st.ReplaceSlurmGPUNodes(c.ID, []store.SlurmGPUNode{{Name: "peer", State: "idle", GPUs: 1}, {Name: "rebooting", State: "down", GPUs: 1}, {Name: "nogres", ListedOnly: true}}); err != nil {
		t.Fatal(err)
	}
	sweep()
	if !exists(late) {
		t.Fatal("a node listed in between was removed on its first sweep after it left again")
	}
	sweep()
	if kicked = append(kicked, deleted()...); exists(late) || len(kicked) != 2 || kicked[1] != late.ID {
		t.Fatalf("late exists %v, announced deleted %v", exists(late), kicked)
	}
}

// cloudNodes is a cloud that lists the given nodes for every entry.
type cloudNodes []string

func (c cloudNodes) NodeNames(context.Context, uint) ([]string, error) { return c, nil }

// The last node with an agent of an E-HPC entry was released (2026-11-18): no
// agent is left to report a list without it, so the list still names it and
// the console said "GPU nodes 1, 1 joined" for good. The cloud no longer has
// it, so the sweep removes it, and with it its name on the list. An entry of
// its own (no cloud) is not asked, and keeps its node.
func TestSweepRemovesTheLastNodeOfACloudEntryTheCloudNoLongerHas(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now().UTC()
	enrollIn := func(name string) (store.SlurmCluster, store.Node) {
		c, err := st.CreateSlurmCluster(store.SlurmCluster{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		n, _, err := st.EnrollSlurmNode(c.Token, name, "compute001")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.DB().Model(&store.Node{}).Where("id = ?", n.ID).Updates(map[string]any{"state": store.NodeStateOffline, "last_seen_at": now.Add(-time.Hour)}).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := st.ReplaceSlurmGPUNodes(c.ID, []store.SlurmGPUNode{{Name: "compute001", State: "idle", GPUs: 1}}); err != nil {
			t.Fatal(err)
		}
		return *c, *n
	}
	cloudEntry, released := enrollIn("ehpc")
	providerID := uint(9)
	if err := st.DB().Model(&store.SlurmCluster{}).Where("id = ?", cloudEntry.ID).Updates(map[string]any{"provider_id": providerID, "provider_cluster_id": "ehpc-hz-1"}).Error; err != nil {
		t.Fatal(err)
	}
	_, own := enrollIn("onprem")
	sweeper := slurmsweep.New(slog.New(slog.DiscardHandler), slurmSweepStore{st}, cloudNodes{"compute002"})
	for i := 0; i < 2; i++ {
		sweeper.Sweep(context.Background(), now.Add(-15*time.Minute))
	}
	if _, err := st.NodeByUUID(released.UUID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the released node remains: %v", err)
	}
	if _, err := st.NodeByUUID(own.UUID); err != nil {
		t.Fatalf("the entry of its own lost its node: %v", err)
	}
	counts, err := st.SlurmGPUNodeCounts()
	if err != nil {
		t.Fatal(err)
	}
	if counts[cloudEntry.ID] != 0 {
		t.Fatalf("the cloud entry still lists %d GPU nodes", counts[cloudEntry.ID])
	}
}

// The sweep's store keeps a node deployments name with the sweep's own
// refusal, naming them; any other node goes as before.
func TestSlurmSweepStoreKeepsANodeADeploymentNames(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c, err := st.CreateSlurmCluster(store.SlurmCluster{Name: "hpc"})
	if err != nil {
		t.Fatal(err)
	}
	named, _, err := st.EnrollSlurmNode(c.Token, "demo", "named")
	if err != nil {
		t.Fatal(err)
	}
	free, _, err := st.EnrollSlurmNode(c.Token, "demo", "free")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{Name: "pinned", ServedName: "pinned", NodeID: named.ID, State: store.DeployStopped})
	if err != nil {
		t.Fatal(err)
	}
	// One call for both: the kept node does not keep the other.
	outcomes, err := (slurmSweepStore{st}).DeleteNodes([]string{named.UUID, free.UUID})
	if err != nil {
		t.Fatal(err)
	}
	var kept *slurmsweep.KeptError
	if err := outcomes[named.UUID]; !errors.As(err, &kept) || len(kept.Deployments) != 1 || kept.Deployments[0] != fmt.Sprintf("pinned (#%d)", dep.ID) {
		t.Fatalf("err = %v, want the deployment named", err)
	}
	if _, err := st.NodeByUUID(named.UUID); err != nil {
		t.Fatalf("the named node went: %v", err)
	}
	if err := outcomes[free.UUID]; err != nil || len(outcomes) != 2 {
		t.Fatalf("free node: %v (outcomes %v)", err, outcomes)
	}
	if _, err := st.NodeByUUID(free.UUID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the free node remains: %v", err)
	}
}
