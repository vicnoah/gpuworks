package store

import (
	"fmt"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
)

// The active runs are found over the state index and their instances over
// the instance indexes: no read walks a whole table, so the cost of creating
// a run stays with the runs still active as the history grows. The fixture is
// fleet-sized (3000 instances over 600 deployments, 2000 finished runs) and the
// plans are checked twice: without statistics, as the server runs (it never
// runs ANALYZE), and after ANALYZE over that data. Statistics gathered over a
// handful of rows make SQLite scan a table it would otherwise search, which
// says nothing about a fleet.
//
//	go test ./internal/server/store -run TestActiveBenchmarkRunsReadOverIndexes -v
func TestActiveBenchmarkRunsReadOverIndexes(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	const nodes, deployments, instances, finished = 200, 600, 3000, 2000
	db := s.DB()
	for i := 1; i <= nodes; i++ {
		if err := db.Exec("INSERT INTO nodes (id, uuid, gpu_count) VALUES (?, ?, 8)", i, fmt.Sprintf("plan-%d", i)).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= deployments; i++ {
		if err := db.Exec("INSERT INTO deployments (id, tenant_id, owner_account_id, name) VALUES (?, 1, 1, ?)", i, fmt.Sprintf("plan-dep-%d", i)).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Instance i is on node i%200+1 of deployment i%600+1, rank 0 in the
	// first and third rounds of 600 and rank 1 in the second.
	for i := 0; i < instances; i++ {
		if err := db.Exec("INSERT INTO instances (tenant_id, uuid, node_id, deployment_id, node_rank, state, phase) VALUES (1, ?, ?, ?, ?, ?, '')",
			fmt.Sprintf("plan-inst-%d", i), i%nodes+1, i%deployments+1, (i/deployments)%2, proto.InstRunning).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < finished; i++ {
		if err := db.Exec("INSERT INTO benchmark_runs (tenant_id, name, target_kind, deployment_id, instance_uuid, state) VALUES (1, ?, 'instance', ?, ?, 'done')",
			fmt.Sprintf("old-%d", i), i%deployments+1, fmt.Sprintf("plan-inst-%d", i%instances)).Error; err != nil {
			t.Fatal(err)
		}
	}
	// pinned measures plan-inst-0 (node 1); unpinned measures deployment 2,
	// whose newest rank 0 instance is plan-inst-1201 (node 2).
	if _, err := s.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{Name: "pinned", TargetKind: "instance", DeploymentID: 1, InstanceUUID: "plan-inst-0", State: "running"}, BenchmarkConflictStart); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{Name: "unpinned", TargetKind: "instance", DeploymentID: 2, State: "pending"}, BenchmarkConflictStart); err != nil {
		t.Fatal(err)
	}

	check := func(stats string) {
		t.Helper()
		var runs []ActiveBenchmarkRun
		var err error
		plans := executedPlans(t, s.db, func() {
			runs, err = s.ActiveBenchmarkRuns()
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 2 || runs[0].Name != "unpinned" || runs[1].Name != "pinned" || runs[0].TargetNodeID != 2 || runs[1].TargetNodeID != 1 {
			t.Fatalf("%s: runs = %+v, want unpinned on node 2 then pinned on node 1", stats, runs)
		}
		if len(plans) != 3 {
			t.Fatalf("%s: ran %d reads, want the active runs, the pinned instances and the deployments' leaders: %+v", stats, len(plans), plans)
		}
		for _, plan := range plans {
			t.Logf("%s: %s -> %v", stats, plan.SQL, plan.Plan)
			for _, table := range []string{"benchmark_runs", "instances"} {
				if plan.scans(table) {
					t.Fatalf("%s: %s walks the whole of %s: %v", stats, plan.SQL, table, plan.Plan)
				}
			}
		}
		if !plans[0].uses("idx_benchmark_runs_state") {
			t.Fatalf("%s: the active runs are not read over the state index: %s %v", stats, plans[0].SQL, plans[0].Plan)
		}
	}
	check("no statistics")
	if err := db.Exec("ANALYZE").Error; err != nil {
		t.Fatal(err)
	}
	check("after ANALYZE")
}

// A run whose pinned instance is gone, or that pinned none, is measuring the
// deployment's newest rank 0 instance; an external target and a deployment
// with no instance left have no node.
func TestActiveBenchmarkRunsResolveTheTargetNode(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	nodes := make([]*Node, 3)
	var err error
	for i := range nodes {
		if nodes[i], err = s.RegisterNode(fmt.Sprintf("n%d", i), HashToken(fmt.Sprintf("n%d", i)), fmt.Sprintf("n%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	dep, err := s.CreateDeployment(&Deployment{Name: "d", ServedName: "d-served", State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := s.CreateDeployment(&Deployment{Name: "empty", ServedName: "empty-served", State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []Instance{
		{UUID: "pinned", DeploymentID: dep.ID, NodeID: nodes[0].ID, NodeRank: 1},
		{UUID: "old-leader", DeploymentID: dep.ID, NodeID: nodes[1].ID},
		{UUID: "worker", DeploymentID: dep.ID, NodeID: nodes[0].ID, NodeRank: 1},
		{UUID: "new-leader", DeploymentID: dep.ID, NodeID: nodes[2].ID},
	} {
		if _, err := s.CreateInstance(&in); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]uint{}
	for _, c := range []struct {
		run  BenchmarkRun
		node uint
	}{
		{BenchmarkRun{Name: "pinned", TargetKind: "instance", DeploymentID: dep.ID, InstanceUUID: "pinned"}, nodes[0].ID},
		{BenchmarkRun{Name: "pinned-gone", TargetKind: "instance", DeploymentID: dep.ID, InstanceUUID: "gone"}, nodes[2].ID},
		{BenchmarkRun{Name: "unpinned", TargetKind: "instance", DeploymentID: dep.ID}, nodes[2].ID},
		{BenchmarkRun{Name: "no-instance-left", TargetKind: "instance", DeploymentID: empty.ID}, 0},
		{BenchmarkRun{Name: "external", TargetKind: "external", InstanceUUID: "pinned"}, 0},
		{BenchmarkRun{Name: "finished", TargetKind: "instance", DeploymentID: dep.ID, State: "failed"}, 0},
	} {
		run := c.run
		if run.State == "" {
			run.State = "running"
		}
		if _, err := s.InTenant(DefaultTenantID).CreateBenchmarkRun(&run, BenchmarkConflictStart); err != nil {
			t.Fatal(err)
		}
		if run.State == "running" {
			want[run.Name] = c.node
		}
	}
	runs, err := s.ActiveBenchmarkRuns()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]uint{}
	for _, run := range runs {
		got[run.Name] = run.TargetNodeID
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("target nodes = %v, want %v", got, want)
	}
}
