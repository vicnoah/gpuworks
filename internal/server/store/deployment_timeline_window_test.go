package store

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
)

// windowTimeline writes a deployment's timeline at fixed times, with a row of
// another deployment in the middle and two rows whose id order and time order
// disagree, and returns the deployment and a reader of a page's codes.
func windowTimeline(t *testing.T) (*Store, *TenantStore, uint, func(time.Duration) time.Time) {
	t.Helper()
	st := newTestStore(t)
	tenant := st.InTenant(DefaultTenantID)
	owner := timelineOwner(t, tenant)
	mine, err := tenant.CreateDeploymentWithRequirements(&Deployment{Name: "chat", ServedName: "chat", OwnerAccountID: owner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := tenant.CreateDeploymentWithRequirements(&Deployment{Name: "embed", ServedName: "embed", OwnerAccountID: owner}, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return base.Add(d) }
	row := func(dep uint, code string, sec int) InstanceEvent {
		return InstanceEvent{DeploymentID: dep, InstanceUUID: "inst-" + code, Kind: EventKindSchedule, Code: code, Data: "{}", CreatedAt: at(time.Duration(sec) * time.Second)}
	}
	rows := []InstanceEvent{
		row(mine.ID, "A100", 100),
		// Written after the next row but stamped earlier.
		row(mine.ID, "B202", 202),
		row(mine.ID, "C200", 200),
		row(other.ID, "X250", 250),
		row(mine.ID, "D300", 300),
		row(mine.ID, "E400", 400),
	}
	if err := st.DB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return st, tenant, mine.ID, at
}

// timelineOwner is the account the test deployments belong to: a deployment
// is created with its owner.
func timelineOwner(t *testing.T, tenant *TenantStore) uint {
	t.Helper()
	owner, _, err := tenant.CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	return owner.ID
}

func timelineCodes(evs []InstanceEvent) string {
	var out []string
	for _, e := range evs {
		if strings.HasPrefix(e.InstanceUUID, "inst-") {
			out = append(out, e.Code)
		}
	}
	return strings.Join(out, ",")
}

// A deployment's timeline read in a time window holds the entries written in
// it, both ends included, newest first: never an entry outside it, nor one of
// another deployment, and rows written a moment out of id order are found at
// either end. A window no entry lies in is empty, and no window reads the
// whole timeline as before (GWKS-948).
func TestDeploymentTimelineReadsOnlyTheWindow(t *testing.T) {
	_, tenant, dep, at := windowTimeline(t)
	sec := func(n int) time.Time { return at(time.Duration(n) * time.Second) }
	for _, c := range []struct {
		name   string
		window EventWindow
		want   string
	}{
		{"both ends exact", EventWindow{Since: sec(200), Until: sec(300)}, "D300,C200,B202"},
		{"since only", EventWindow{Since: sec(201)}, "E400,D300,B202"},
		{"until only", EventWindow{Until: sec(201)}, "C200,A100"},
		{"inside the out-of-order pair", EventWindow{Since: sec(201), Until: sec(299)}, "B202"},
		{"between entries", EventWindow{Since: sec(101), Until: sec(199)}, ""},
		{"before every entry", EventWindow{Since: sec(0), Until: sec(50)}, ""},
		{"after every entry", EventWindow{Since: sec(500), Until: sec(600)}, ""},
		{"until before since", EventWindow{Since: sec(300), Until: sec(200)}, ""},
		{"no window", EventWindow{}, "E400,D300,C200,B202,A100"},
	} {
		got, err := tenant.DeploymentTimelineIn(dep, c.window, 0, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if timelineCodes(got) != c.want {
			t.Errorf("%s = %q, want %q", c.name, timelineCodes(got), c.want)
		}
	}
	whole, err := tenant.DeploymentTimeline(dep, 0, 0)
	if err != nil || timelineCodes(whole) != "E400,D300,C200,B202,A100" {
		t.Fatalf("the timeline without a window = %q (%v)", timelineCodes(whole), err)
	}
}

// The cursor pages through the window alone: every entry in it once, in
// order, and none outside it.
func TestDeploymentTimelinePagesWithinTheWindow(t *testing.T) {
	_, tenant, dep, at := windowTimeline(t)
	window := EventWindow{Since: at(150 * time.Second), Until: at(450 * time.Second)}
	var got []InstanceEvent
	before := uint(0)
	for page := 0; page < 10; page++ {
		evs, err := tenant.DeploymentTimelineIn(dep, window, before, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) == 0 {
			break
		}
		if len(evs) > 1 {
			t.Fatalf("page %d has %d entries, want at most 1", page, len(evs))
		}
		got = append(got, evs...)
		before = evs[len(evs)-1].ID
	}
	if timelineCodes(got) != "E400,D300,C200,B202" {
		t.Fatalf("paged through %q, want E400,D300,C200,B202", timelineCodes(got))
	}
}

// Identical milestones in a row fold to the newest one the window holds: a
// run that goes on past the end of the window still shows in it, as its last
// row there, rather than vanishing because its newest row lies outside.
func TestDeploymentTimelineFoldsWithinTheWindow(t *testing.T) {
	st := newTestStore(t)
	tenant := st.InTenant(DefaultTenantID)
	dep, err := tenant.CreateDeploymentWithRequirements(&Deployment{Name: "chat", ServedName: "chat", OwnerAccountID: timelineOwner(t, tenant)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	var rows []InstanceEvent
	for i := 0; i < 6; i++ {
		rows = append(rows, InstanceEvent{DeploymentID: dep.ID, InstanceUUID: "inst-pull", Kind: "state", Code: instanceEventStatusUpdated,
			Data: fmt.Sprintf(`{"state":"pulling","phase":"image_pull","bytes_done":%d}`, i), CreatedAt: base.Add(time.Duration(i) * time.Minute)})
	}
	if err := st.DB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	got, err := tenant.DeploymentTimelineIn(dep.ID, EventWindow{Since: base, Until: base.Add(150 * time.Second)}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != rows[2].ID {
		t.Fatalf("the run inside the window folded to %+v, want its last row there (id %d)", got, rows[2].ID)
	}
	whole, err := tenant.DeploymentTimeline(dep.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var pulls []uint
	for _, e := range whole {
		if e.InstanceUUID == "inst-pull" {
			pulls = append(pulls, e.ID)
		}
	}
	if len(pulls) != 1 || pulls[0] != rows[5].ID {
		t.Fatalf("without a window the run folded to %v, want its newest row (id %d)", pulls, rows[5].ID)
	}
}

// A window is read as a range of the (deployment_id, id) index, bounded at
// both ends and in index order: a window long past costs the rows in it, not
// a pass over the deployment's whole history, nothing reads the table, and
// nothing is sorted in a temporary b-tree. The read without a window walks
// the same index without the bounds.
func TestDeploymentTimelineWindowQueryPlan(t *testing.T) {
	st, _, dep, at := windowTimeline(t)
	window := EventWindow{Since: at(150 * time.Second), Until: at(350 * time.Second)}
	ids, empty, err := st.historyIDRange(window.Since, window.Until)
	if err != nil || empty {
		t.Fatalf("id range = %+v %v %v", ids, empty, err)
	}
	windowed, windowedArgs := windowedScope(timelineDeploymentScope, []any{dep}, ids, window)
	for _, c := range []struct {
		name, scope, index string
		args               []any
	}{
		{"window", windowed, "idx_instance_events_deployment_id_id (deployment_id=? AND id>? AND id<?)", windowedArgs},
		{"no window", timelineDeploymentScope, "idx_instance_events_deployment_id_id (deployment_id=?)", []any{dep}},
	} {
		joined := timelinePlan(t, st, c.scope, c.args)
		t.Logf("%s: %s", c.name, joined)
		if !strings.Contains(joined, c.index) {
			t.Errorf("%s is not read along %s: %s", c.name, c.index, joined)
		}
		if strings.Contains(joined, "SCAN instance_events") || strings.Contains(joined, "TEMP B-TREE") {
			t.Errorf("%s scans the table or sorts: %s", c.name, joined)
		}
	}
}

func timelinePlan(t *testing.T, st *Store, scope string, scopeArgs []any) string {
	t.Helper()
	args := append(append([]any(nil), scopeArgs...), uint(0), uint(0), 100)
	var plan []struct{ Detail string }
	if err := st.DB().Raw("EXPLAIN QUERY PLAN "+fmt.Sprintf(eventTimelineQuery, scope), args...).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	var text []string
	for _, row := range plan {
		text = append(text, row.Detail)
	}
	return strings.Join(text, " | ")
}

// A deployment with a long history read in a small window reads the rows of
// the window, not its history: with 20,000 entries written over the days
// before, a ten-minute window holding three entries reads those three (the
// rows its scope selects, counted with the same predicate), whatever the
// history holds, and answers them newest first.
func TestDeploymentTimelineSmallWindowReadsBoundedRows(t *testing.T) {
	st := newTestStore(t)
	tenant := st.InTenant(DefaultTenantID)
	dep, err := tenant.CreateDeploymentWithRequirements(&Deployment{Name: "chat", ServedName: "chat", OwnerAccountID: timelineOwner(t, tenant)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	const history = 20000
	rows := make([]InstanceEvent, 0, history+3)
	for i := 0; i < history; i++ {
		// Ten seconds apart, ending more than an hour before the window,
		// each its own milestone so nothing folds.
		rows = append(rows, InstanceEvent{DeploymentID: dep.ID, InstanceUUID: "inst-old", Kind: "state", Code: instanceEventStatusUpdated,
			Data: fmt.Sprintf(`{"state":"pulling","phase":"p%d"}`, i), CreatedAt: base.Add(time.Duration(i) * 10 * time.Second)})
	}
	start := base.Add(history*10*time.Second + time.Hour)
	for i, code := range []string{"W1", "W2", "W3"} {
		rows = append(rows, InstanceEvent{DeploymentID: dep.ID, InstanceUUID: "inst-" + code, Kind: EventKindSchedule, Code: code, Data: "{}", CreatedAt: start.Add(time.Duration(i+1) * time.Minute)})
	}
	if err := st.DB().CreateInBatches(&rows, 1000).Error; err != nil {
		t.Fatal(err)
	}
	window := EventWindow{Since: start, Until: start.Add(10 * time.Minute)}
	got, err := tenant.DeploymentTimelineIn(dep.ID, window, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if timelineCodes(got) != "W3,W2,W1" {
		t.Fatalf("the window answered %q, want W3,W2,W1", timelineCodes(got))
	}
	ids, empty, err := st.historyIDRange(window.Since, window.Until)
	if err != nil || empty {
		t.Fatalf("id range = %+v %v %v", ids, empty, err)
	}
	scope, args := windowedScope(timelineDeploymentScope, []any{dep.ID}, ids, window)
	var read int64
	if err := st.DB().Raw("SELECT COUNT(*) FROM instance_events WHERE "+scope, args...).Scan(&read).Error; err != nil {
		t.Fatal(err)
	}
	if read != 3 {
		t.Fatalf("the window's scope selects %d rows of a %d-row history, want the 3 in it", read, history)
	}
	var spanned int64
	if err := st.DB().Raw("SELECT COUNT(*) FROM instance_events WHERE deployment_id = ? AND id >= ? AND id <= ?", dep.ID, ids.from, ids.to).Scan(&spanned).Error; err != nil {
		t.Fatal(err)
	}
	if spanned != 3 {
		t.Fatalf("the index range the window reads spans %d rows, want the 3 in it", spanned)
	}
}

// The monitor's read across tenants is the same window: a bounded range of
// the deployment's index, the window's rows only, whatever the history.
func TestStoreDeploymentTimelineReadsOnlyTheWindow(t *testing.T) {
	st, _, dep, at := windowTimeline(t)
	sec := func(n int) time.Time { return at(time.Duration(n) * time.Second) }
	got, err := st.DeploymentTimelineIn(dep, EventWindow{Since: sec(201)}, 0, 0)
	if err != nil || timelineCodes(got) != "E400,D300,B202" {
		t.Fatalf("the window from 201 s across tenants = %q (%v), want E400,D300,B202", timelineCodes(got), err)
	}
	if got, err := st.DeploymentTimelineIn(dep, EventWindow{Since: sec(500)}, 0, 0); err != nil || len(got) != 0 {
		t.Fatalf("a window after every entry = %d entries (%v), want none", len(got), err)
	}
	whole, err := st.DeploymentTimeline(dep, 0, 0)
	if err != nil || timelineCodes(whole) != "E400,D300,C200,B202,A100" {
		t.Fatalf("without a window = %q (%v)", timelineCodes(whole), err)
	}
	scope, args, empty, err := st.deploymentTimelineScope(dep, EventWindow{Since: sec(201)})
	if err != nil || empty {
		t.Fatalf("scope = %v %v", empty, err)
	}
	if joined := timelinePlan(t, st, scope, args); !strings.Contains(joined, "idx_instance_events_deployment_id_id (deployment_id=? AND id>?)") || strings.Contains(joined, "TEMP B-TREE") {
		t.Errorf("the window since 201 s is not a bounded range of the deployment's index: %s", joined)
	}
}

// windowLookups records the queries that turn a time window into ids:
// instance_events read by created_at alone, naming no deployment.
type windowLookups struct {
	n    atomic.Int64
	mu   sync.Mutex
	seen []struct {
		sql  string
		vars []any
	}
}

func (w *windowLookups) Load() int64 { return w.n.Load() }

func countWindowLookups(t *testing.T, st *Store) *windowLookups {
	t.Helper()
	w := &windowLookups{}
	note := func(db *gorm.DB) {
		sql := db.Statement.SQL.String()
		// The test's own EXPLAIN of a lookup is not a lookup.
		if strings.HasPrefix(sql, "EXPLAIN") {
			return
		}
		if strings.Contains(sql, "instance_events") && strings.Contains(sql, "created_at") && !strings.Contains(sql, "deployment_id") {
			w.n.Add(1)
			w.mu.Lock()
			w.seen = append(w.seen, struct {
				sql  string
				vars []any
			}{sql, append([]any(nil), db.Statement.Vars...)})
			w.mu.Unlock()
		}
	}
	for name, register := range map[string]func() error{
		"row": func() error { return st.DB().Callback().Row().After("gorm:row").Register("test:lookup_row", note) },
		"query": func() error {
			return st.DB().Callback().Query().After("gorm:query").Register("test:lookup_query", note)
		},
		"raw": func() error { return st.DB().Callback().Raw().After("gorm:raw").Register("test:lookup_raw", note) },
	} {
		if err := register(); err != nil {
			t.Fatalf("register the %s callback: %v", name, err)
		}
	}
	return w
}

// A window resolved once is read by any number of timeline reads, across
// tenants and in the tenant, without its ids being looked up again, and
// reads the rows a window each read resolves for itself reads.
func TestResolvedEventWindowIsLookedUpOnce(t *testing.T) {
	st, tenant, dep, at := windowTimeline(t)
	sec := func(n int) time.Time { return at(time.Duration(n) * time.Second) }
	lookups := countWindowLookups(t, st)

	resolved, err := st.ResolveEventWindow(EventWindow{Since: sec(201)})
	if err != nil {
		t.Fatal(err)
	}
	if n := lookups.Load(); n != 2 {
		t.Fatalf("resolving the window ran %d lookups, want 2", n)
	}
	// Each lookup is a range of the created_at index - what it reads is the
	// window's edge, not the table.
	for _, q := range lookups.seen {
		var plan []struct{ Detail string }
		if err := st.DB().Raw("EXPLAIN QUERY PLAN "+q.sql, q.vars...).Scan(&plan).Error; err != nil {
			t.Fatal(err)
		}
		var detail []string
		for _, row := range plan {
			detail = append(detail, row.Detail)
		}
		joined := strings.Join(detail, " | ")
		if !strings.Contains(joined, "USING COVERING INDEX idx_instance_events_created_at (created_at") || strings.Contains(joined, "SCAN instance_events") || strings.Contains(joined, "TEMP B-TREE") {
			t.Errorf("window lookup %q is not a range of the created_at index: %s", q.sql, joined)
		}
	}
	for i := 0; i < 3; i++ {
		got, err := st.DeploymentTimelineIn(dep, resolved, 0, 0)
		if err != nil || timelineCodes(got) != "E400,D300,B202" {
			t.Fatalf("read %d of the resolved window = %q (%v), want E400,D300,B202", i, timelineCodes(got), err)
		}
	}
	if got, err := tenant.DeploymentTimelineIn(dep, resolved, 0, 0); err != nil || timelineCodes(got) != "E400,D300,B202" {
		t.Fatalf("the tenant's read of the resolved window = %q (%v)", timelineCodes(got), err)
	}
	if again, err := st.ResolveEventWindow(resolved); err != nil || again != resolved {
		t.Fatalf("resolving a resolved window = %+v (%v), want it unchanged", again, err)
	}
	if n := lookups.Load(); n != 2 {
		t.Fatalf("reads of a resolved window ran %d lookups in all, want only the 2 that resolved it", n)
	}

	// A window that is not resolved is still looked up by the read itself.
	if got, err := st.DeploymentTimelineIn(dep, EventWindow{Since: sec(201)}, 0, 0); err != nil || timelineCodes(got) != "E400,D300,B202" {
		t.Fatalf("the unresolved window = %q (%v)", timelineCodes(got), err)
	}
	if n := lookups.Load(); n != 4 {
		t.Fatalf("an unresolved read ran %d lookups, want 2 more", n-2)
	}

	// A window no entry lies in resolves empty, and its reads return none
	// without a lookup; an open window needs none.
	empty, err := st.ResolveEventWindow(EventWindow{Since: sec(500)})
	if err != nil || !empty.empty {
		t.Fatalf("a window after every entry resolved to %+v (%v), want empty", empty, err)
	}
	before := lookups.Load()
	if got, err := st.DeploymentTimelineIn(dep, empty, 0, 0); err != nil || len(got) != 0 {
		t.Fatalf("the empty window = %d entries (%v), want none", len(got), err)
	}
	open, err := st.ResolveEventWindow(EventWindow{})
	if err != nil || open.resolved {
		t.Fatalf("an open window resolved to %+v (%v), want it as is", open, err)
	}
	if got, err := st.DeploymentTimelineIn(dep, open, 0, 0); err != nil || timelineCodes(got) != "E400,D300,C200,B202,A100" {
		t.Fatalf("the open window = %q (%v)", timelineCodes(got), err)
	}
	if n := lookups.Load(); n != before {
		t.Fatalf("reading an empty and an open window ran %d lookups, want none", n-before)
	}
}
