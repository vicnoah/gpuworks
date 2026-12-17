package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// timelineStatements records every deployment timeline query the store
// issues - the folding window query, told apart by its LAG - with its
// arguments, so a test can read the plan of exactly what a request ran. It
// also counts the lookups that turn a time window into ids (a query of
// instance_events by created_at alone, naming no deployment).
type timelineStatements struct {
	mu   sync.Mutex
	seen []struct {
		sql  string
		vars []any
	}
	lookups int
}

// counts is how many timeline queries and window lookups were recorded.
func (r *timelineStatements) counts() (timelines, lookups int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.seen), r.lookups
}

func recordTimelineStatements(t *testing.T, st *store.Store) *timelineStatements {
	t.Helper()
	rec := &timelineStatements{}
	note := func(db *gorm.DB) {
		sql := db.Statement.SQL.String()
		// The test's own EXPLAIN of a recorded query is not a query the
		// requests ran.
		if strings.HasPrefix(sql, "EXPLAIN") || !strings.Contains(sql, "instance_events") {
			return
		}
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if !strings.Contains(sql, "OVER (") {
			if strings.Contains(sql, "created_at") && !strings.Contains(sql, "deployment_id") {
				rec.lookups++
			}
			return
		}
		rec.seen = append(rec.seen, struct {
			sql  string
			vars []any
		}{sql, append([]any(nil), db.Statement.Vars...)})
	}
	for name, register := range map[string]func() error{
		"row": func() error { return st.DB().Callback().Row().After("gorm:row").Register("test:timeline_row", note) },
		"query": func() error {
			return st.DB().Callback().Query().After("gorm:query").Register("test:timeline_query", note)
		},
		"raw": func() error { return st.DB().Callback().Raw().After("gorm:raw").Register("test:timeline_raw", note) },
	} {
		if err := register(); err != nil {
			t.Fatalf("register the %s callback: %v", name, err)
		}
	}
	return rec
}

// The monitor's overview and service page read each deployment's events in
// the requested range as one window of the timeline, not by paging the
// timeline back from its newest entry (GWKS-986): every timeline query they
// run is a range of the (deployment_id, id) index bounded below by the
// window, so what a request reads is the window's rows, not a long
// history's. The events themselves are those of the range, as before.
func TestMonitorReadsEachDeploymentsEventsAsAWindow(t *testing.T) {
	fx := newMonitorFixtureBase(t)
	const history = 3000
	rows := make([]store.InstanceEvent, 0, history+3)
	old := fx.now.Add(-48 * time.Hour)
	for i := 0; i < history; i++ {
		// Two days old, each its own milestone so nothing folds.
		rows = append(rows, store.InstanceEvent{DeploymentID: fx.dep.ID, InstanceUUID: "old-instance", Kind: "state",
			Data: fmt.Sprintf(`{"state":"pulling","phase":"p%d"}`, i), CreatedAt: old.Add(time.Duration(i) * time.Second)})
	}
	rows = append(rows,
		// Just outside the hour.
		store.InstanceEvent{DeploymentID: fx.dep.ID, InstanceUUID: "early-instance", Kind: "state", Data: `{"state":"stopped"}`, CreatedAt: fx.now.Add(-61 * time.Minute)},
		store.InstanceEvent{DeploymentID: fx.dep.ID, InstanceUUID: "gone-instance", Kind: "state", Data: `{"state":"failed"}`, CreatedAt: fx.now.Add(-50 * time.Minute)},
		store.InstanceEvent{DeploymentID: fx.dep.ID, InstanceUUID: fx.inst.UUID, Kind: "state", Data: `{"state":"running"}`, CreatedAt: fx.now.Add(-10 * time.Minute)},
	)
	// Two more deployments with an entry in the hour each, so the overview
	// reads three deployments in the same window.
	for i := 0; i < 2; i++ {
		other, err := createDeployment(fx.st, &store.Deployment{Name: fmt.Sprintf("other-%d", i), Engine: "vllm", Replicas: 1, State: store.DeployActive})
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, store.InstanceEvent{DeploymentID: other.ID, InstanceUUID: fmt.Sprintf("other-%d", i), Kind: "state", Data: `{"state":"pulling"}`, CreatedAt: fx.now.Add(-5 * time.Minute)})
	}
	if err := fx.st.DB().CreateInBatches(&rows, 500).Error; err != nil {
		t.Fatal(err)
	}
	rec := recordTimelineStatements(t, fx.st)
	svc := newMonitorAPIService(fx.st, fx.ts, func() time.Time { return fx.now }, nil, nil, nil)

	overview, err := svc.Overview(context.Background(), time.Hour)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	// The window is the same for every deployment, so the overview turns it
	// into ids once (two lookups) and then reads each deployment once.
	if timelines, lookups := rec.counts(); timelines != 3 || lookups != 2 {
		t.Errorf("the overview over three deployments ran %d timeline queries and %d window lookups, want 3 and 2", timelines, lookups)
	}
	overviewTimelines, overviewLookups := rec.counts()
	var kinds []string
	for _, e := range overview.Events {
		kinds = append(kinds, e.Kind+":"+e.InstanceUUID)
	}
	if got, want := strings.Join(kinds, ","), "instance_running:"+fx.inst.UUID+",instance_failed:gone-instance"; got != want {
		t.Errorf("overview events = %s, want %s", got, want)
	}
	detail, err := svc.Deployment(context.Background(), fx.dep.ID, time.Hour)
	if err != nil {
		t.Fatalf("Deployment: %v", err)
	}
	if timelines, lookups := rec.counts(); timelines-overviewTimelines != 1 || lookups-overviewLookups != 2 {
		t.Errorf("the service page ran %d timeline queries and %d window lookups, want 1 and 2", timelines-overviewTimelines, lookups-overviewLookups)
	}
	if got, want := strings.Join(detail.LogInstances, ","), fx.inst.UUID+",gone-instance"; got != want {
		t.Errorf("log_instances = %s, want %s", got, want)
	}

	rec.mu.Lock()
	seen := rec.seen
	rec.mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("no timeline query was recorded")
	}
	for i, s := range seen {
		var plan []struct{ Detail string }
		if err := fx.st.DB().Raw("EXPLAIN QUERY PLAN "+s.sql, s.vars...).Scan(&plan).Error; err != nil {
			t.Fatalf("explain query %d: %v", i, err)
		}
		var text []string
		for _, row := range plan {
			text = append(text, row.Detail)
		}
		joined := strings.Join(text, " | ")
		if !strings.Contains(joined, "idx_instance_events_deployment_id_id (deployment_id=? AND id>?") {
			t.Errorf("timeline query %d is not bounded by the window: %s", i, joined)
		}
		if strings.Contains(joined, "SCAN instance_events") || strings.Contains(joined, "TEMP B-TREE") {
			t.Errorf("timeline query %d scans the table or sorts: %s", i, joined)
		}
	}
	// One window read per deployment per request: the overview reads each
	// of the three once, the service page its own once.
	if len(seen) != 4 {
		t.Errorf("%d timeline queries for the two requests, want 4", len(seen))
	}
}
