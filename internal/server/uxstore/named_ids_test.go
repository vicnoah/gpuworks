package uxstore

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/sqliteutil"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestNamedIDs ./internal/server/uxstore/

// NamedIDs is the highest deployment, API key and account id any day's
// tables name: none in an empty file, the highest across days, and a
// deployment the day's summaries name after its request rows are gone.
func TestNamedIDsReadsEveryDay(t *testing.T) {
	c := newClock(day0)
	s, _ := openTest(t, testOpts(c))
	ctx := context.Background()
	if got, err := s.NamedIDs(ctx); err != nil || got != (sqliteutil.NamedIDs{}) {
		t.Fatalf("an empty file names %+v, %v", got, err)
	}

	first := okReq("r1", 4, day0.UnixMilli())
	first.APIKeyID, first.UserID = 9, 2
	second := okReq("r2", 7, day0.Add(24*time.Hour).UnixMilli())
	second.APIKeyID, second.UserID = 3, 5
	s.Observe(first)
	s.Observe(second)
	mustSync(t, s, false)
	if got, err := s.NamedIDs(ctx); err != nil || got != (sqliteutil.NamedIDs{Deployment: 7, APIKey: 9, User: 5}) {
		t.Fatalf("two days name %+v, %v, want deployment 7, key 9, account 5", got, err)
	}

	// A day's request rows can be sampled away while its summaries stay.
	if _, err := s.writer.Exec(`DELETE FROM ` + reqPrefix + dayOf(second.ReceivedMS)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.NamedIDs(ctx); err != nil || got != (sqliteutil.NamedIDs{Deployment: 7, APIKey: 9, User: 2}) {
		t.Fatalf("summaries alone name %+v, %v, want deployment 7 from them", got, err)
	}
	for _, prefix := range []string{gridPrefix, cntPrefix} {
		if _, err := s.writer.Exec(`DELETE FROM ` + prefix + dayOf(second.ReceivedMS)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.NamedIDs(ctx); err != nil || got.Deployment != 7 {
		t.Fatalf("the latency summary alone names %+v, %v, want deployment 7 from it", got, err)
	}
}

// Every MAX NamedIDs runs is one search of an index or primary key that
// leads with the id, never a scan of a day's requests, and a day written
// before the account index existed gets it when the file is opened.
func TestNamedIDsSearchesAnIndex(t *testing.T) {
	c := newClock(day0)
	s, path := openTest(t, testOpts(c))
	s.Observe(okReq("r1", 4, day0.UnixMilli()))
	mustSync(t, s, false)
	day := dayOf(day0.UnixMilli())
	if _, err := s.writer.Exec(`DROP INDEX ` + reqPrefix + day + `_user`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, path, testOpts(c))
	want := map[string]string{
		reqPrefix + day + ".deployment_id":  "SEARCH req_" + day + " USING COVERING INDEX req_" + day + "_dep",
		reqPrefix + day + ".api_key_id":     "SEARCH req_" + day + " USING COVERING INDEX req_" + day + "_key",
		reqPrefix + day + ".user_id":        "SEARCH req_" + day + " USING COVERING INDEX req_" + day + "_user",
		gridPrefix + day + ".deployment_id": "SEARCH grid_" + day + " USING COVERING INDEX grid_" + day + "_dep",
		cntPrefix + day + ".deployment_id":  "SEARCH cnt_" + day + " USING PRIMARY KEY",
		latPrefix + day + ".deployment_id":  "SEARCH lat_" + day + " USING PRIMARY KEY",
	}
	cols := dayIDColumns(day)
	if len(cols) != len(want) {
		t.Fatalf("%d id columns a day, want %d", len(cols), len(want))
	}
	for _, col := range cols {
		plan := strings.Join(schemaFreshPlan(t, s.reader, sqliteutil.MaxIDQuery(col)), "; ")
		if w := want[col.Table+"."+col.Column]; strings.Contains(plan, "SCAN") || plan != w {
			t.Errorf("MAX(%s) of %s plans %q, want %q", col.Column, col.Table, plan, w)
		}
	}
}

// schemaFreshPlan is the plan db gives query on one connection, after a
// read that makes the connection load the schema: a pooled connection
// opened before an index was created plans with the schema it last read,
// while a statement it runs is prepared again on the current one.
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
