package store

import (
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

// An admission round reads the queued, pending and running runs over the
// state index and never the finished history (ADR 0124, verification): the
// plan of each read is a search of an index, with no sort, and with two
// thousand finished runs on record a round returns only the open ones.
func TestBenchmarkAdmissionReadsOnlyOpenRuns(t *testing.T) {
	s := newTestStore(t)
	db := s.DB()
	for name, q := range map[string]*gorm.DB{
		"open runs":   openBenchmarkRunsQuery(db),
		"queued runs": queuedBenchmarkRunsQuery(db).Select("count(*)"),
	} {
		stmt := q.Session(&gorm.Session{DryRun: true}).Find(&[]BenchmarkRun{}).Statement
		var plan []struct{ Detail string }
		if err := db.Raw("EXPLAIN QUERY PLAN "+stmt.SQL.String(), stmt.Vars...).Scan(&plan).Error; err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var text []string
		for _, row := range plan {
			text = append(text, row.Detail)
		}
		joined := strings.Join(text, " | ")
		t.Logf("%s: %s", name, joined)
		if !strings.Contains(joined, "idx_benchmark_runs_state") || strings.Contains(joined, "SCAN benchmark_runs") {
			t.Errorf("%s does not search the state index: %s", name, joined)
		}
		if strings.Contains(joined, "TEMP B-TREE") {
			t.Errorf("%s sorts: %s", name, joined)
		}
	}

	finished := make([]BenchmarkRun, 2000)
	for i := range finished {
		finished[i] = BenchmarkRun{TenantID: DefaultTenantID, Name: "history", LoadOrigin: "server", State: []string{"done", "failed", "canceled"}[i%3]}
	}
	if err := db.CreateInBatches(finished, 500).Error; err != nil {
		t.Fatal(err)
	}
	holder := createRun(t, s, BenchmarkRun{Name: "holder", TargetKind: "external", LoadOrigin: "server"}, BenchmarkConflictRefuse)
	queued := createRun(t, s, BenchmarkRun{Name: "waiting", TargetKind: "external", LoadOrigin: "server"}, BenchmarkConflictQueue)
	if holder.State != "pending" || queued.State != "queued" {
		t.Fatalf("holder %q queued %q", holder.State, queued.State)
	}
	var returned int64
	if err := db.Callback().Query().After("gorm:query").Register("test:benchmark-rows-read", func(tx *gorm.DB) {
		if tx.Statement.Table == "benchmark_runs" {
			returned += tx.Statement.RowsAffected
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove("test:benchmark-rows-read") })
	if _, err := s.BenchmarkExecutionWrites(t.Context()).Admit(BenchmarkAdmissionRound{Now: time.Now().UTC(), MaxWait: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if returned > 2 {
		t.Fatalf("an admission round read %d benchmark rows; only the 2 open ones are its business", returned)
	}
}
