package api

import (
	"encoding/json"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/slurmcluster"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// wholeListRead is a read of every deployment or every instance: of one
// tenant, the list the API answers a caller with (the statement holds the
// tenant's placeholder), or of every tenant, what the fleet's views read.
var wholeListRead = regexp.MustCompile("^SELECT \\* FROM [`\"]?(deployments|instances)[`\"]?( WHERE tenant_id = \\?)? ORDER BY id desc$")

// With the server's list snapshot on, the deployment and instance lists read
// every deployment and instance once between changes rather than on every
// request; what a page shows - an instance's pull, its message - is current
// all the same, and each page is exactly the page the per-request read gives.
func TestDeploymentAndInstanceListsShareTheSnapshot(t *testing.T) {
	f := newListFixture(t, 3)
	plain := &apiHandlers{d: Deps{Store: f.st}}
	f.handler.d.Lists = deployment.NewLists(f.st, nil, nil)
	var tableReads atomic.Int64
	if err := f.st.DB().Callback().Query().After("gorm:query").Register("test:list_table_reads", func(tx *gorm.DB) {
		if wholeListRead.MatchString(strings.TrimSpace(tx.Statement.SQL.String())) {
			tableReads.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.st.DB().Callback().Query().Remove("test:list_table_reads") })

	for _, path := range []string{"/api/v1/deployments?page=1&page_size=4", "/api/v1/instances?page=1&page_size=4"} {
		serve := f.handler.listDeployments
		plainServe := plain.listDeployments
		if path[8:17] == "instances" {
			serve, plainServe = f.handler.listInstances, plain.listInstances
		}
		f.get(t, serve, path)
		tableReads.Store(0)
		for range 3 {
			if got, want := f.get(t, serve, path), f.get(t, plainServe, path); string(got) != string(want) {
				t.Fatalf("%s from the snapshot differs from the per-request read:\n%s\nwant\n%s", path, got, want)
			}
		}
		// The per-request reads above read the tables 3 x 2 times; the snapshot none.
		if n := tableReads.Load(); n != 6 {
			t.Fatalf("%s: 3 unchanged requests read every deployment or instance %d times beyond the per-request path's 6", path, n-6)
		}
	}

	// An instance reports progress, which announces no change: the next page
	// shows it.
	if err := f.st.UpdateInstanceStatus(proto.InstanceStatus{UUID: "inst-extra-2", State: proto.InstRunning, Message: "serving 42 requests"}); err != nil {
		t.Fatal(err)
	}
	var page dto.ListPage[dto.Instance]
	if err := json.Unmarshal(f.get(t, f.handler.listInstances, "/api/v1/instances?page=1&page_size=50&q=inst-extra-2"), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Message != "serving 42 requests" {
		t.Fatalf("instance page = %+v, want the reported message", page.Items)
	}
}

// The dashboard's summary and its attention items count the deployments by
// the snapshot's states: with nothing changed they read no deployment or
// instance row, and their counts are those the per-request read gives. The list's state filter and state order read
// the same states.
func TestDashboardAndStateFilterReadTheSnapshotStates(t *testing.T) {
	f := newListFixture(t, 3)
	plain := &apiHandlers{d: Deps{Store: f.st}, slurm: slurmcluster.New()}
	f.handler.d.Lists = deployment.NewLists(f.st, nil, nil)
	f.handler.slurm = slurmcluster.New()
	var tableReads atomic.Int64
	if err := f.st.DB().Callback().Query().After("gorm:query").Register("test:dashboard_table_reads", func(tx *gorm.DB) {
		if wholeListRead.MatchString(strings.TrimSpace(tx.Statement.SQL.String())) {
			tableReads.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.st.DB().Callback().Query().Remove("test:dashboard_table_reads") })
	f.st.EnableFleetNodeSnapshot(nil)
	for _, path := range []string{"/api/v1/dashboard/summary", "/api/v1/dashboard/attention", "/api/v1/deployments?page=1&page_size=50&state=running", "/api/v1/deployments?page=1&page_size=50&sort=-state"} {
		serve, plainServe := f.handler.dashboardSummary, plain.dashboardSummary
		switch {
		case strings.Contains(path, "/deployments"):
			serve, plainServe = f.handler.listDeployments, plain.listDeployments
		case strings.Contains(path, "/attention"):
			serve, plainServe = f.handler.dashboardAttention, plain.dashboardAttention
		}
		f.get(t, serve, path)
		want := f.get(t, plainServe, path)
		tableReads.Store(0)
		for range 3 {
			if got := f.get(t, serve, path); string(got) != string(want) {
				t.Fatalf("%s from the snapshot differs from the per-request read:\n%s\nwant\n%s", path, got, want)
			}
		}
		if n := tableReads.Load(); n != 0 {
			t.Fatalf("%s: 3 unchanged requests read every deployment or instance %d times, want 0", path, n)
		}
	}
}

// The overview polls attention every 15 s per open session and refreshes it on
// every node event, so its offline count reads the fleet snapshot: unchanged
// requests read the node table no more than once between them.
func TestDashboardAttentionReadsTheFleetSnapshot(t *testing.T) {
	f := newListFixture(t, 3)
	f.handler.d.Lists = deployment.NewLists(f.st, nil, nil)
	f.handler.slurm = slurmcluster.New()
	f.st.EnableFleetNodeSnapshot(nil)
	nodeReads := countWholeNodeReads(t, f.st)
	f.get(t, f.handler.dashboardAttention, "/api/v1/dashboard/attention")
	nodeReads.Store(0)
	for range 5 {
		f.get(t, f.handler.dashboardAttention, "/api/v1/dashboard/attention")
	}
	if n := nodeReads.Load(); n != 0 {
		t.Fatalf("5 unchanged attention requests read every node %d times, want 0", n)
	}
}

// The controller placing a deployment that has no instance yet changes its
// state with nothing written: on a node whose model needs a download it reads
// failed. The state filter reads that at once, as the row the list shows
// does.
func TestStateFilterFollowsTheControllersPlacement(t *testing.T) {
	f := newListFixture(t, 0)
	model, err := f.st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/placed", Revision: "main", Name: "org/placed"})
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := f.st.ListNodes()
	if err != nil || len(nodes) == 0 {
		t.Fatalf("nodes %v: %v", nodes, err)
	}
	node := nodes[0]
	if _, err := f.st.UpsertModelFile(&store.ModelFile{ModelID: model.ID, NodeID: node.ID, State: proto.MFDownloadRequired, Path: "/placed"}); err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(f.st, &store.Deployment{Name: "placed", ModelID: model.ID, Replicas: 1, State: store.DeployActive})
	if err != nil {
		t.Fatal(err)
	}
	prep := newTestPreparation()
	f.handler.d.Preparation = prep
	f.handler.d.Lists = deployment.NewLists(f.st, prep, nil)
	filtered := func(state string) map[string]string {
		t.Helper()
		var page dto.ListPage[dto.Deployment]
		if err := json.Unmarshal(f.get(t, f.handler.listDeployments, "/api/v1/deployments?page=1&page_size=50&state="+state), &page); err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, row := range page.Items {
			out[row.Name] = row.State
		}
		return out
	}
	if got := filtered("pending"); got[dep.Name] != "pending" {
		t.Fatalf("before a placement the pending filter lists %v, want %q pending", got, dep.Name)
	}
	prep.place(dep.ID, node.ID)
	if got := filtered("failed"); got[dep.Name] != "failed" {
		t.Fatalf("after the controller's placement the failed filter lists %v, want %q failed", got, dep.Name)
	}
	if got := filtered("pending"); got[dep.Name] != "" {
		t.Fatalf("after the controller's placement the pending filter still lists %q as %q", dep.Name, got[dep.Name])
	}
}
