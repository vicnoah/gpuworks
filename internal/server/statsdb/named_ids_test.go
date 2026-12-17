package statsdb

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/rollup"
	"gpuworks.ai/gpuworks/internal/sqliteutil"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestNamedIDs ./internal/server/statsdb/

// NamedIDs is the highest deployment id any roll-up names, hourly or daily:
// an empty file names none, each kind of write can raise it, and the daily
// rows keep naming it after the hourly ones are trimmed.
func TestNamedIDsReadsEveryDeploymentRollUp(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	want := func(dep int64) {
		t.Helper()
		got, err := s.NamedIDs(ctx)
		if err != nil || got != (sqliteutil.NamedIDs{Deployment: dep}) {
			t.Fatalf("NamedIDs = %+v, %v, want deployment %d", got, err, dep)
		}
	}
	want(0)

	var q rollup.Quality
	q.Requests, q.Completed = 1, 1
	if err := s.AddQuality(ctx, map[rollup.QualityKey]rollup.Quality{{HourMS: hourMS(21, 1), DeploymentID: 17}: q}); err != nil {
		t.Fatal(err)
	}
	want(17)
	if err := s.AddGPUTime(ctx, map[rollup.GPUTimeKey]rollup.GPUTime{{HourMS: hourMS(21, 2), DeploymentID: 23, GPUModel: "A100"}: {GPUSeconds: 60, WholeGPUSeconds: 60}}, nil); err != nil {
		t.Fatal(err)
	}
	want(23)
	if err := s.ReplaceSchedulingHours(ctx, []SchedulingHour{{HourMS: hourMS(21, 3), Deployments: []SchedulingDeployment{{DeploymentID: 31, AwakeSeconds: 60, PresentSeconds: 60}}}}); err != nil {
		t.Fatal(err)
	}
	want(31)

	if err := s.RollupDay(ctx, rollup.DayOf(time.UnixMilli(hourMS(21, 3)), time.UTC), time.UTC); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Retain(ctx, hourMS(22, 0), 0); err != nil {
		t.Fatal(err)
	}
	if hourly, daily, err := s.RowCount(ctx, KindQuality); err != nil || hourly != 0 || daily == 0 {
		t.Fatalf("after the roll-up and the trim: %d hourly and %d daily quality rows, %v", hourly, daily, err)
	}
	want(31)
}

// Every MAX NamedIDs runs is one search of an index that leads with the
// id, never a scan of a table that may hold years of hours, and a file
// written before the indexes existed gets them when it is opened. The plan
// must name the id's own index: without it SQLite still says SEARCH, over
// the primary key that leads with the hour, which walks it whole.
func TestNamedIDsSearchesAnIndex(t *testing.T) {
	s, path := openTest(t)
	for _, c := range idColumns {
		if _, err := s.writer.Exec(`DROP INDEX ` + c.Table + `_deployment`); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if len(idColumns) != 6 {
		t.Fatalf("%d id columns, want the six deployment roll-ups", len(idColumns))
	}
	for _, c := range idColumns {
		plan := schemaFreshPlan(t, s.reader, sqliteutil.MaxIDQuery(c))
		joined := strings.Join(plan, "; ")
		if strings.Contains(joined, "SCAN") || !strings.Contains(joined, "SEARCH "+c.Table+" USING COVERING INDEX "+c.Table+"_deployment") {
			t.Errorf("MAX(%s) of %s plans %q, want a search of its index", c.Column, c.Table, joined)
		}
	}
}

// The id indexes leave the reads by time range on the primary key and make
// one deployment's range a search of both columns, never a walk of every
// row the deployment has.
func TestIDIndexesKeepTheRangeReads(t *testing.T) {
	s, _ := openTest(t)
	for _, c := range []struct{ query, want string }{
		{`SELECT hour_ms FROM quality_hourly WHERE hour_ms >= 1 AND hour_ms < 2 AND deployment_id = 3`, "quality_hourly_deployment (deployment_id=? AND hour_ms>? AND hour_ms<?)"},
		{`SELECT day FROM quality_daily WHERE day >= 1 AND day < 2 AND deployment_id = 3`, "quality_daily_deployment (deployment_id=? AND day>? AND day<?)"},
		{`SELECT hour_ms FROM gpu_time_hourly WHERE hour_ms >= 1 AND hour_ms < 2 AND deployment_id = 3`, "gpu_time_hourly_deployment (deployment_id=? AND hour_ms>? AND hour_ms<?)"},
		{`SELECT day FROM gpu_time_daily WHERE day >= 1 AND day < 2 AND deployment_id = 3`, "gpu_time_daily_deployment (deployment_id=? AND day>? AND day<?)"},
		{`SELECT deployment_id, SUM(awake_seconds) FROM sched_deployment_hourly WHERE hour_ms >= 1 AND hour_ms < 2 GROUP BY deployment_id`, "sqlite_autoindex_sched_deployment_hourly_1 (hour_ms>? AND hour_ms<?)"},
		{`SELECT deployment_id, SUM(awake_seconds) FROM sched_deployment_daily WHERE day >= 1 AND day < 2 GROUP BY deployment_id`, "sqlite_autoindex_sched_deployment_daily_1 (day>? AND day<?)"},
		{`SELECT deployment_id, gpu_model FROM gpu_time_hourly WHERE hour_ms >= 1 AND hour_ms < 2 GROUP BY deployment_id, gpu_model`, "sqlite_autoindex_gpu_time_hourly_1 (hour_ms>? AND hour_ms<?)"},
		{`SELECT requests FROM quality_hourly WHERE hour_ms = 1 AND deployment_id = 2 AND priority_class = ''`, "sqlite_autoindex_quality_hourly_1 (hour_ms=? AND deployment_id=? AND priority_class=?)"},
	} {
		plan := strings.Join(schemaFreshPlan(t, s.reader, c.query), "; ")
		if strings.Contains(plan, "SCAN") || !strings.Contains(plan, c.want) {
			t.Errorf("%s\nplans %q, want %q", c.query, plan, c.want)
		}
	}
}

// schemaFreshPlan is the plan db gives query on one connection, after a read that
// makes the connection load the schema: a pooled connection opened before
// the indexes were created plans with the schema it last read, while a
// statement it runs is prepared again on the current one.
func schemaFreshPlan(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.QueryContext(ctx, `EXPLAIN QUERY PLAN `+query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return plan
}
