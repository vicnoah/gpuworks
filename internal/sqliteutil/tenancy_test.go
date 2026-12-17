package sqliteutil

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

func tenancyDB(t *testing.T, schema int) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "file.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range []string{TenancyTableDDL, fmt.Sprintf(`PRAGMA user_version = %d`, schema)} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return db
}

func schemaOf(t *testing.T, db *sql.DB) int {
	t.Helper()
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// One tenant leaves the file's schema version as the releases before the
// tenancy record read it; the second tenant marks the file with the tenants
// schema version, and neither the record nor the mark ever goes down.
//
//	CGO_ENABLED=0 go test -run 'TestRaiseTenancy' ./internal/sqliteutil/
func TestRaiseTenancyMarksTheSchemaOnlyFromASecondTenant(t *testing.T) {
	db := tenancyDB(t, 4)
	if got, err := ReadTenancy(db); err != nil || got != 0 {
		t.Fatalf("a new record = %d, %v; want 0", got, err)
	}
	if err := RaiseTenancy(db, 1, 5); err != nil {
		t.Fatal(err)
	}
	if got, v := mustTenancy(t, db), schemaOf(t, db); got != 1 || v != 4 {
		t.Fatalf("one tenant: tenancy %d, schema %d; want 1 and 4", got, v)
	}
	if err := RaiseTenancy(db, 2, 5); err != nil {
		t.Fatal(err)
	}
	if got, v := mustTenancy(t, db), schemaOf(t, db); got != 2 || v != 5 {
		t.Fatalf("a second tenant: tenancy %d, schema %d; want 2 and 5", got, v)
	}
	if err := RaiseTenancy(db, 1, 5); err != nil {
		t.Fatal(err)
	}
	if got, v := mustTenancy(t, db), schemaOf(t, db); got != 2 || v != 5 {
		t.Fatalf("raising to 1 again: tenancy %d, schema %d; want 2 and 5", got, v)
	}
	for _, bad := range []int{0, -1} {
		if err := RaiseTenancy(db, bad, 5); err == nil {
			t.Fatalf("a tenancy version of %d was recorded", bad)
		}
	}
}

// A file already above the tenants schema version (a later layout) keeps
// its version: the mark never lowers it.
func TestRaiseTenancyNeverLowersTheSchemaVersion(t *testing.T) {
	db := tenancyDB(t, 7)
	if err := RaiseTenancy(db, 2, 5); err != nil {
		t.Fatal(err)
	}
	if got, v := mustTenancy(t, db), schemaOf(t, db); got != 2 || v != 7 {
		t.Fatalf("tenancy %d, schema %d; want 2 and 7", got, v)
	}
}

// The record and the mark commit together: a record that cannot be written
// leaves the schema version as it was, so a file is never marked for
// tenants without saying which tenancy version marked it.
func TestRaiseTenancyRollsBackTheMarkWithTheRecord(t *testing.T) {
	db := tenancyDB(t, 4)
	if _, err := db.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON tenancy BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := RaiseTenancy(db, 2, 5); err == nil {
		t.Fatal("a refused record was reported as written")
	}
	if got, v := mustTenancy(t, db), schemaOf(t, db); got != 0 || v != 4 {
		t.Fatalf("after a refused record: tenancy %d, schema %d; want 0 and 4", got, v)
	}
}

func mustTenancy(t *testing.T, db *sql.DB) int {
	t.Helper()
	v, err := ReadTenancy(db)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
