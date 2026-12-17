package app

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/sqliteutil"
)

// fileContents is every row of every table in a SQLite file, its schema
// and its user_version, read beside the store that has it open.
func fileContents(t *testing.T, path string) map[string][]string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out := map[string][]string{}
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	out["user_version"] = []string{fmt.Sprint(version)}
	out["sqlite_master"] = queryRows(t, db, `SELECT type, name, tbl_name, sql FROM sqlite_master`)
	for _, row := range out["sqlite_master"] {
		if fields := strings.Split(row, "\x1f"); fields[0] == "table" {
			out[fields[1]] = queryRows(t, db, `SELECT * FROM "`+fields[1]+`"`)
		}
	}
	return out
}

func queryRows(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		fields := make([]string, len(values))
		for i, v := range values {
			fields[i] = fmt.Sprint(v)
		}
		out = append(out, strings.Join(fields, "\x1f"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// The raise serve open hands to tenant creation writes only the tenancy
// record of each data file: its row, and the user_version that
// RaiseTenancy marks in the same transaction so a release older than the
// record refuses the file (ADR 0136 decision 8.2). Every other row of
// every table, and the schema, are as before. This is what the
// member_local_reads_outside_fanout exemption allows the raiser to write
// (scripts/arch-constraints.md).
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestTheDataFileRaiseWritesOnlyTheTenancyRecord ./internal/server/app/
func TestTheDataFileRaiseWritesOnlyTheTenancyRecord(t *testing.T) {
	dir := t.TempDir()
	main := openMainStore(t, filepath.Join(dir, "gpuworks.db"))
	t.Cleanup(func() { _ = main.Close() })
	files := openServerFiles(t, dir)
	defer files.close(t)
	files.record(t, 5)
	raise, err := readyDataFiles(context.Background(), main, slog.New(slog.NewTextHandler(io.Discard, nil)),
		dataFile{"ux.db", files.ux}, dataFile{"stats.db", files.stats})
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{"ux.db": filepath.Join(dir, "ux.db"), "stats.db": filepath.Join(dir, "stats.db")}
	before := map[string]map[string][]string{}
	for name, path := range paths {
		before[name] = fileContents(t, path)
	}
	if err := raise(store.TenancyMarkerVersion); err != nil {
		t.Fatal(err)
	}
	for name, path := range paths {
		after := fileContents(t, path)
		if got := after["tenancy"]; len(got) != 1 || got[0] != "1\x1f"+fmt.Sprint(sqliteutil.SecondTenantTenancy) {
			t.Fatalf("%s's tenancy record after the raise = %q", name, got)
		}
		if after["user_version"][0] == before[name]["user_version"][0] {
			t.Fatalf("%s's user_version stayed %s", name, after["user_version"][0])
		}
		for table, rows := range before[name] {
			if table == "tenancy" || table == "user_version" {
				continue
			}
			if strings.Join(after[table], "\n") != strings.Join(rows, "\n") {
				t.Errorf("%s: the raise changed %s:\nbefore %q\nafter  %q", name, table, rows, after[table])
			}
		}
		if len(after) != len(before[name]) {
			t.Errorf("%s: the raise added a table: %d tables, before %d", name, len(after), len(before[name]))
		}
		if len(before[name]["sqlite_master"]) < 3 {
			t.Fatalf("%s: read only %d schema entries", name, len(before[name]["sqlite_master"]))
		}
	}
}
