package store

import (
	"regexp"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
)

func TestSlurmClusterDeleteBlockersCountOnlineAgentsAndNodesWithInstances(t *testing.T) {
	s := newTestStore(t)
	a := newSlurmCluster(t, s, "a")
	b := newSlurmCluster(t, s, "b")
	free := newSlurmCluster(t, s, "free")
	nodeOf := map[string]uint{}
	for _, c := range []*SlurmCluster{a, a, a, b, free} {
		name := "n" + string(rune('0'+len(nodeOf)))
		n, _, err := s.EnrollSlurmNode(c.Token, "demo-"+c.Name, name)
		if err != nil {
			t.Fatal(err)
		}
		nodeOf[name] = n.ID
	}
	setState := func(name, state string) {
		if err := s.DB().Model(&Node{}).Where("id = ?", nodeOf[name]).Update("state", state).Error; err != nil {
			t.Fatal(err)
		}
	}
	// a: n0 and n1 online; n2 offline with two live instances and one leaving. b: n3 offline with a leaving instance only. free: n4 offline, idle.
	setState("n0", NodeStateOnline)
	setState("n1", NodeStateOnline)
	setState("n2", NodeStateOffline)
	setState("n3", NodeStateOffline)
	setState("n4", NodeStateOffline)
	inst := func(uuid, node, state string) {
		if err := s.DB().Create(&Instance{TenantID: DefaultTenantID, UUID: uuid, NodeID: nodeOf[node], State: state}).Error; err != nil {
			t.Fatal(err)
		}
	}
	inst("i1", "n2", proto.InstRunning)
	inst("i2", "n2", proto.InstStarting)
	inst("i3", "n2", proto.InstRemoving)
	inst("i4", "n3", proto.InstPendingRemoval)

	got, err := s.SlurmClusterDeleteBlockers(a.ID, b.ID, free.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := (SlurmDeleteBlockers{Online: 2, Instances: 1}); got[a.ID] != want {
		t.Fatalf("a = %+v, want %+v", got[a.ID], want)
	}
	// Instances count nodes holding them, not rows; a leaving row holds nothing.
	if _, held := got[b.ID]; held {
		t.Fatalf("b = %+v, want no blocker", got[b.ID])
	}
	if _, held := got[free.ID]; held {
		t.Fatalf("free = %+v, want no blocker", got[free.ID])
	}
	// Asking for one entry reads that entry only.
	if one, err := s.SlurmClusterDeleteBlockers(b.ID); err != nil || len(one) != 0 {
		t.Fatalf("b alone = %v, %v", one, err)
	}
	nodes, err := s.SlurmClusterNodes(a.ID)
	if err != nil || len(nodes) != 3 || nodes[0].ID != nodeOf["n0"] {
		t.Fatalf("a's nodes = %v, %v", nodes, err)
	}
}

// A deployment that names a node of the entry - its node_id, or in its node
// list - keeps the entry from being deleted with its nodes as surely as an
// instance does, and the list says so before the deletion is tried
// (GWKS-588). Only an entry nothing else blocks is read for it: one with an
// agent online is blocked already.
func TestSlurmClusterDeleteBlockersCountDeploymentsThatNameTheNodes(t *testing.T) {
	s := newTestStore(t)
	named := newSlurmCluster(t, s, "named")
	busy := newSlurmCluster(t, s, "busy")
	free := newSlurmCluster(t, s, "free")
	enroll := func(c *SlurmCluster, name, state string) *Node {
		n, _, err := s.EnrollSlurmNode(c.Token, "demo-"+c.Name, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.DB().Model(&Node{}).Where("id = ?", n.ID).Update("state", state).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	first, second := enroll(named, "named-0", NodeStateOffline), enroll(named, "named-1", NodeStateOffline)
	busyNode := enroll(busy, "busy-0", NodeStateOnline)
	enroll(free, "free-0", NodeStateOffline)
	outside, err := s.RegisterNode("outside", HashToken("outside"), "outside")
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range []*Deployment{
		// A multi-node deployment led from a node outside the entry, with a
		// follower on it: only its node list names the entry's node.
		{Name: "multi", ServedName: "multi", NodeID: outside.ID, NodeIDs: jsonUintList(outside.ID, second.ID), NNodes: 2, State: DeployStopped},
		{Name: "single", ServedName: "single", NodeID: first.ID, NodeIDs: jsonUintList(first.ID), State: DeployStopped},
		{Name: "both", ServedName: "both", NodeID: first.ID, NodeIDs: jsonUintList(first.ID, second.ID), NNodes: 2, State: DeployStopped},
		{Name: "on-busy", ServedName: "on-busy", NodeID: busyNode.ID, NodeIDs: jsonUintList(busyNode.ID), State: DeployStopped},
		{Name: "elsewhere", ServedName: "elsewhere", NodeID: outside.ID, NodeIDs: jsonUintList(outside.ID), State: DeployActive},
	} {
		if _, err := s.CreateDeployment(dep); err != nil {
			t.Fatal(err)
		}
	}
	for _, asked := range [][]uint{{named.ID, busy.ID, free.ID}, nil} {
		got, err := s.SlurmClusterDeleteBlockers(asked...)
		if err != nil {
			t.Fatal(err)
		}
		if want := (SlurmDeleteBlockers{Deployments: 3}); got[named.ID] != want {
			t.Fatalf("asked %v: named = %+v, want %+v (each deployment once)", asked, got[named.ID], want)
		}
		if want := (SlurmDeleteBlockers{Online: 1}); got[busy.ID] != want {
			t.Fatalf("asked %v: busy = %+v, want %+v", asked, got[busy.ID], want)
		}
		if _, held := got[free.ID]; held {
			t.Fatalf("asked %v: free = %+v, want no blocker", asked, got[free.ID])
		}
	}
}

// The blockers are read on every list of the entries, with the entries' ids:
// those reads, and the read of an entry's nodes, go over the entry index, and
// none of them, with the ids or without, scans the node table. The plans are those of the statements the calls run, with an entry
// an agent blocks and one nothing does, so the unblocked entries' nodes are
// read too.
func TestSlurmClusterDeleteBlockerQueriesUseTheNodeIndex(t *testing.T) {
	s := newTestStore(t)
	busy, free := newSlurmCluster(t, s, "busy"), newSlurmCluster(t, s, "free")
	for _, c := range []struct {
		entry *SlurmCluster
		state string
	}{{busy, NodeStateOnline}, {free, NodeStateOffline}} {
		n, _, err := s.EnrollSlurmNode(c.entry.Token, "demo-"+c.entry.Name, c.entry.Name+"-0")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.DB().Model(&Node{}).Where("id = ?", n.ID).Update("state", c.state).Error; err != nil {
			t.Fatal(err)
		}
	}
	nodeTable := regexp.MustCompile(`\bnodes\b`)
	for _, asked := range [][]uint{{busy.ID, free.ID}, nil} {
		var err error
		plans := executedPlans(t, s.reader(), func() {
			if _, err = s.SlurmClusterDeleteBlockers(asked...); err == nil {
				_, err = s.SlurmClusterNodes(free.ID)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		read := 0
		for _, p := range plans {
			if !nodeTable.MatchString(p.SQL) {
				continue
			}
			read++
			if p.scans("nodes") {
				t.Errorf("asked %v: %s scans the node table: %v", asked, p.SQL, p.Plan)
			}
			// The list asks with its entries' ids (Memory.Views in
			// slurmcluster); unasked, the online count may go over the
			// state index instead.
			if asked != nil && !p.uses("idx_node_slurm") {
				t.Errorf("asked %v: %s does not use idx_node_slurm: %v", asked, p.SQL, p.Plan)
			}
		}
		// online agents, nodes with instances, the unblocked entries' nodes
		// and the entry's nodes
		if read != 4 {
			t.Fatalf("asked %v: %d node reads, want 4: %+v", asked, read, plans)
		}
	}
}

// A node that enrolls, or an instance that is synced, is tied to the other
// when the entry was made from the instance's cloud cluster; nothing else is.
func TestSlurmNodeAndCloudInstanceAreLinkedBothWays(t *testing.T) {
	s := newTestStore(t)
	acct := &Provider{Name: "ali", Kind: "aliyun"}
	if err := s.DB().Create(acct).Error; err != nil {
		t.Fatal(err)
	}
	entry, err := s.CreateSlurmCluster(SlurmCluster{Name: "ehpc", ServerURL: "https://gw", RunAs: "root", InstallDir: "/i", ScriptDir: "/s",
		IdleReturnSeconds: 60, PendingTimeoutSeconds: 600, ProviderID: &acct.ID, ProviderClusterID: "ehpc-1"})
	if err != nil {
		t.Fatal(err)
	}
	plain := newSlurmCluster(t, s, "plain")
	row := func(ext, name, cluster string) ProviderInstance {
		return ProviderInstance{ProviderID: acct.ID, ExternalID: ext, Name: name, HPCClusterID: cluster, HPCScheduler: "slurm"}
	}
	if err := s.SyncProviderInstances(acct.ID, []ProviderInstance{
		row("i-0", HPCInstanceName("ehpc-1", "gpu0"), "ehpc-1"), row("i-1", HPCInstanceName("ehpc-1", "gpu1"), "ehpc-1"),
		row("i-other", HPCInstanceName("ehpc-2", "gpu0"), "ehpc-2"), {ProviderID: acct.ID, ExternalID: "i-plain", Name: "gpu0"},
	}); err != nil {
		t.Fatal(err)
	}
	link := func(ext string) uint {
		r, err := s.ProviderInstanceByExternalID(acct.ID, ext)
		if err != nil || r == nil {
			t.Fatalf("%s: %v", ext, err)
		}
		return r.NodeID
	}
	n0, _, err := s.EnrollSlurmNode(entry.Token, "demo", "gpu0")
	if err != nil {
		t.Fatal(err)
	}
	// Enrolling again changes nothing; another entry's node of the same name is no one's instance.
	if _, _, err := s.EnrollSlurmNode(entry.Token, "demo", "gpu0"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnrollSlurmNode(plain.Token, "other", "gpu0"); err != nil {
		t.Fatal(err)
	}
	if link("i-0") != n0.ID || link("i-1") != 0 || link("i-other") != 0 || link("i-plain") != 0 {
		t.Fatalf("after enrolling gpu0: i-0 %d (node %d), i-1 %d, i-other %d, i-plain %d", link("i-0"), n0.ID, link("i-1"), link("i-other"), link("i-plain"))
	}
	// A later sync links the instance of a node that enrolled before it was listed.
	n1, _, err := s.EnrollSlurmNode(entry.Token, "demo", "gpu-late")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SyncProviderInstances(acct.ID, []ProviderInstance{
		row("i-0", HPCInstanceName("ehpc-1", "gpu0"), "ehpc-1"), row("i-1", HPCInstanceName("ehpc-1", "gpu1"), "ehpc-1"),
		row("i-late", HPCInstanceName("ehpc-1", "gpu-late"), "ehpc-1"),
	}); err != nil {
		t.Fatal(err)
	}
	if link("i-0") != n0.ID || link("i-late") != n1.ID || link("i-1") != 0 {
		t.Fatalf("after the sync: i-0 %d, i-late %d (node %d), i-1 %d", link("i-0"), link("i-late"), n1.ID, link("i-1"))
	}
}
