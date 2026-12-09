package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A node a deployment names among its nodes, or runs an instance on, is not
// deleted, even when nothing runs there; the refusal lists those deployments
// and whether they can all go with the node. With withIdleDeployments the
// stopped, empty ones go in the same transaction; any other keeps every row
// (GWKS-558).
func TestDeletingANodeListsTheDeploymentsThatUseIt(t *testing.T) {
	st := newTestStore(t)
	node, err := st.RegisterNode("used-node", HashToken("used"), "used-node")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.RegisterNode("other-node", HashToken("other"), "other-node")
	if err != nil {
		t.Fatal(err)
	}
	pinned, _ := st.CreateDeployment(&Deployment{Name: "pinned", ServedName: "pinned", NodeID: node.ID, State: DeployStopped})
	distributed, _ := st.CreateDeployment(&Deployment{Name: "distributed", ServedName: "distributed", NodeID: other.ID, NodeIDs: jsonUintList(other.ID, node.ID), State: DeployStopped})
	elsewhere, _ := st.CreateDeployment(&Deployment{Name: "elsewhere", ServedName: "elsewhere", NodeID: other.ID, NodeIDs: jsonUintList(other.ID), State: DeployActive})

	refusal := func(err error) *NodeReferenceError {
		t.Helper()
		var refused *NodeReferenceError
		if !errors.As(err, &refused) || !errors.Is(err, ErrReferenced) {
			t.Fatalf("err = %v, want a *NodeReferenceError", err)
		}
		return refused
	}
	ids := func(refs []DeploymentReference) []uint {
		out := make([]uint, len(refs))
		for i, ref := range refs {
			out[i] = ref.ID
		}
		return out
	}

	refused := refusal(st.DeleteNode(node.UUID))
	if got := ids(refused.Deployments); len(got) != 2 || got[0] != pinned.ID || got[1] != distributed.ID || !refused.AllIdle() {
		t.Fatalf("refusal = %+v, want the two stopped deployments that name the node, all idle", refused.Deployments)
	}

	// An instance of a deployment that does not name the node still keeps
	// it, and makes the deployments not all idle.
	if _, err := st.CreateInstance(&Instance{UUID: "elsewhere-1", DeploymentID: elsewhere.ID, NodeID: node.ID, State: "running"}); err != nil {
		t.Fatal(err)
	}
	// A stopped deployment with a row left is still tearing down.
	if _, err := st.CreateInstance(&Instance{UUID: "distributed-1", DeploymentID: distributed.ID, NodeID: other.ID, State: "stopped"}); err != nil {
		t.Fatal(err)
	}
	_, err = st.DeleteNodeAndDeployments(node.UUID, true, PlatformProcess)
	refused = refusal(err)
	if got := ids(refused.Deployments); len(got) != 3 || refused.AllIdle() {
		t.Fatalf("refusal = %+v, want three deployments, not all idle", refused.Deployments)
	}
	for _, ref := range refused.Deployments {
		if ref.ID == distributed.ID && ref.Instances != 1 || ref.ID == elsewhere.ID && (ref.Instances != 1 || ref.State != DeployActive) {
			t.Fatalf("reference %+v miscounted", ref)
		}
	}
	for _, id := range []uint{pinned.ID, distributed.ID, elsewhere.ID} {
		if _, err := st.GetDeployment(id); err != nil {
			t.Fatalf("a refused deletion removed deployment %d: %v", id, err)
		}
	}
	if _, err := st.NodeByUUID(node.UUID); err != nil {
		t.Fatalf("a refused deletion removed the node: %v", err)
	}

	for _, uuid := range []string{"elsewhere-1", "distributed-1"} {
		if err := st.DeleteInstance(uuid); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := st.DeleteNodeAndDeployments(node.UUID, true, PlatformProcess)
	if err != nil || len(deleted) != 2 {
		t.Fatalf("delete with the stopped deployments = %+v, %v", deleted, err)
	}
	if _, err := st.NodeByUUID(node.UUID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("node = %v, want it gone", err)
	}
	for _, id := range []uint{pinned.ID, distributed.ID} {
		if _, err := st.GetDeployment(id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deployment %d = %v, want it gone with the node", id, err)
		}
	}
	if _, err := st.GetDeployment(elsewhere.ID); err != nil {
		t.Fatalf("a deployment that did not use the node went with it: %v", err)
	}
	if err := st.DeleteNode(other.UUID); err == nil {
		t.Fatal("the node an active deployment names was deleted")
	}
}

// An unreadable node list names every node: it cannot say it does not use
// this one.
func TestAnUnreadableNodeListKeepsTheNode(t *testing.T) {
	st := newTestStore(t)
	node, err := st.RegisterNode("any-node", HashToken("any"), "any-node")
	if err != nil {
		t.Fatal(err)
	}
	broken, _ := st.CreateDeployment(&Deployment{Name: "broken", ServedName: "broken", NodeIDs: "{not json", State: DeployStopped})
	var refused *NodeReferenceError
	if err := st.DeleteNode(node.UUID); !errors.As(err, &refused) || len(refused.Deployments) != 1 || refused.Deployments[0].ID != broken.ID {
		t.Fatalf("err = %v, want the deployment with the unreadable list named", err)
	}
}

func jsonUintList(ids ...uint) string {
	out := "["
	for i, id := range ids {
		if i > 0 {
			out += ","
		}
		out += fmt.Sprint(id)
	}
	return out + "]"
}

// A dead node's rows only waiting to be removed go with it, so they do not
// make the stopped deployment that owns them look busy: the deployment is
// idle for this deletion and goes with the node and its rows. A leaving row
// on another node still counts.
func TestADeadNodesLeavingRowsDoNotKeepItsStoppedDeployment(t *testing.T) {
	st := newTestStore(t)
	dead, err := st.RegisterNode("dead-node", HashToken("dead"), "dead-node")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.RegisterNode("other-node", HashToken("other"), "other-node")
	if err != nil {
		t.Fatal(err)
	}
	dep, _ := st.CreateDeployment(&Deployment{Name: "stuck", ServedName: "stuck", NodeID: dead.ID, NodeIDs: jsonUintList(dead.ID), State: DeployStopped})
	for _, row := range []*Instance{
		{UUID: "stuck-removing", DeploymentID: dep.ID, NodeID: dead.ID, State: "removing"},
		{UUID: "stuck-pending", DeploymentID: dep.ID, NodeID: dead.ID, State: "pending-removal"},
	} {
		if _, err := st.CreateInstance(row); err != nil {
			t.Fatal(err)
		}
	}
	refs, err := st.NodeDeploymentReferences(dead.ID)
	if err != nil || len(refs) != 1 || refs[0].ID != dep.ID || refs[0].Instances != 0 || !refs[0].Idle() {
		t.Fatalf("references = %+v, %v; want the stopped deployment, idle", refs, err)
	}
	// The same state on another node is a teardown that node has to confirm.
	if _, err := st.CreateInstance(&Instance{UUID: "elsewhere-removing", DeploymentID: dep.ID, NodeID: other.ID, State: "removing"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DeleteNodeAndDeployments(dead.UUID, true, PlatformProcess); err == nil {
		t.Fatal("a deployment still tearing down on another node went with the node")
	}
	if err := st.DeleteInstance("elsewhere-removing"); err != nil {
		t.Fatal(err)
	}
	deleted, err := st.DeleteNodeAndDeployments(dead.UUID, true, PlatformProcess)
	if err != nil || len(deleted) != 1 || deleted[0].ID != dep.ID {
		t.Fatalf("delete = %+v, %v", deleted, err)
	}
	for _, uuid := range []string{"stuck-removing", "stuck-pending"} {
		if _, err := st.InstanceByUUID(uuid); err == nil {
			t.Fatalf("row %s outlived its node", uuid)
		}
	}
	if _, err := st.GetDeployment(dep.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deployment = %v, want it gone", err)
	}
	if _, err := st.NodeByUUID(dead.UUID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("node = %v, want it gone", err)
	}
}

// The rows a node's deletion takes along are announced like any other
// deleted instance, once the deletion commits: a snapshot kept by the
// instance generation (the gateway's routes, a wake lease) is stale the
// moment they are gone (GWKS-599).
func TestDeletingANodeAnnouncesTheInstanceRowsThatGoWithIt(t *testing.T) {
	st := newTestStore(t)
	dead, err := st.RegisterNode("dead-node", HashToken("dead"), "dead-node")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.RegisterNode("other-node", HashToken("other"), "other-node")
	if err != nil {
		t.Fatal(err)
	}
	dep, _ := st.CreateDeployment(&Deployment{Name: "moved", ServedName: "moved", NodeID: other.ID, NodeIDs: jsonUintList(other.ID), State: DeployActive})
	for _, row := range []*Instance{
		{UUID: "moved-removing", DeploymentID: dep.ID, NodeID: dead.ID, State: "removing"},
		{UUID: "moved-pending", DeploymentID: dep.ID, NodeID: dead.ID, State: "pending-removal"},
		{UUID: "moved-running", DeploymentID: dep.ID, NodeID: other.ID, State: "running"},
	} {
		if _, err := st.CreateInstance(row); err != nil {
			t.Fatal(err)
		}
	}
	sub := st.Bus.Subscribe(16, "instance")
	defer sub.Close()
	before := st.Bus.Generation("instance")
	if err := st.DeleteNode(dead.UUID); err != nil {
		t.Fatal(err)
	}
	if got := st.Bus.Generation("instance"); got < before+2 {
		t.Fatalf("instance generation %d -> %d, want it moved once per deleted row", before, got)
	}
	deleted := map[string]bool{}
	for len(deleted) < 2 {
		select {
		case ev := <-sub.C():
			if ev.Reason != "deleted" {
				t.Fatalf("event %+v, want only deletions", ev)
			}
			deleted[ev.Key] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("deleted instances announced: %v, want moved-removing and moved-pending", deleted)
		}
	}
	if !deleted["moved-removing"] || !deleted["moved-pending"] {
		t.Fatalf("deleted instances announced: %v", deleted)
	}
	select {
	case ev := <-sub.C():
		t.Fatalf("unexpected event %+v: the row on the other node stays", ev)
	default:
	}
}

// The reference check reads the nodes' instances and the deployments whose
// node_id they are over the node indexes, and the deployments it reports by
// id. The one read that walks the deployments table is the stored node
// lists (listsOtherNodes): it reads only id and node_ids, and only of the
// deployments whose list can name a node other than their node_id, so no
// single-node deployment's list is decoded. The plans are those of the
// statements nodeReferences runs.
func TestNodeReferenceQueriesUseTheNodeIndexes(t *testing.T) {
	st := newTestStore(t)
	node, err := st.RegisterNode("n", HashToken("n"), "n")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.RegisterNode("o", HashToken("o"), "o")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := st.CreateDeployment(&Deployment{Name: fmt.Sprint("single-", i), ServedName: fmt.Sprint("single-", i), NodeID: node.ID, NodeIDs: jsonUintList(node.ID), State: DeployStopped}); err != nil {
			t.Fatal(err)
		}
	}
	multi, err := st.CreateDeployment(&Deployment{Name: "multi", ServedName: "multi", NodeID: other.ID, NodeIDs: jsonUintList(other.ID, node.ID), NNodes: 2, State: DeployStopped})
	if err != nil {
		t.Fatal(err)
	}
	var refs []DeploymentReference
	plans := executedPlans(t, st.DB(), func() { refs, err = nodeReferences(st.DB(), []uint{node.ID}) })
	if err != nil || len(refs) != 4 {
		t.Fatalf("references = %+v, %v; want the three single-node deployments and multi", refs, err)
	}
	placed, lists := 0, 0
	for _, p := range plans {
		switch {
		case strings.Contains(p.SQL, "FROM instances WHERE node_id IN"):
			placed++
			for _, index := range []string{"idx_instances_node_id", "idx_deployments_node_id"} {
				if !p.uses(index) {
					t.Errorf("%s does not use %s: %v", p.SQL, index, p.Plan)
				}
			}
		case strings.Contains(p.SQL, listsOtherNodes):
			lists++
			continue
		}
		for _, table := range []string{"instances", "deployments"} {
			if p.scans(table) {
				t.Errorf("%s scans %s: %v", p.SQL, table, p.Plan)
			}
		}
	}
	if placed != 1 || lists != 1 {
		t.Fatalf("ran %d placement and %d list reads, want one each: %+v", placed, lists, plans)
	}
	var listed []Deployment
	if err := st.DB().Select("ID").Where(listsOtherNodes).Find(&listed).Error; err != nil || len(listed) != 1 || listed[0].ID != multi.ID {
		t.Fatalf("lists read = %+v, %v; want only the multi-node deployment's", listed, err)
	}
}
