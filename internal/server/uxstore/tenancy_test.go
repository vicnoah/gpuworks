package uxstore

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

// releasedSchemaVersion is the newest ux.db schema version the releases
// from before the tenancy record read (v26.12.0 and later): their
// initSchema refuses a file whose PRAGMA user_version is above it.
const releasedSchemaVersion = 2

// openAsAnEarlierRelease opens path the way a release from before the
// tenancy record does: it refuses a file above releasedSchemaVersion, and
// the only tables it reads besides its own are the per-day ones, found by
// the name patterns of listDays (unchanged since then). It returns the days
// such a release would read.
func openAsAnEarlierRelease(t *testing.T, path string) ([]string, error) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v > releasedSchemaVersion {
		return nil, fmt.Errorf("uxstore: file schema version %d is newer than %d", v, releasedSchemaVersion)
	}
	return listDays(db)
}

func hasTenancyTable(t *testing.T, path string) bool {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'tenancy'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// A file this build writes while the main database has one tenant keeps the
// schema version the earlier releases read, so a rollback opens it; from the
// second tenant on it is marked tenantsSchemaVersion and an earlier release
// refuses it, while this build still opens it (ADR 0136 decision 8.2).
//
//	CGO_ENABLED=0 go test -run 'TestTenancyRecord' ./internal/server/uxstore/
func TestTenancyRecordKeepsTheFileOpenableUntilASecondTenant(t *testing.T) {
	c := newClock(day0)
	path := filepath.Join(t.TempDir(), "ux.db")
	s := openAt(t, path, testOpts(c))
	if v := userVersion(t, path); v != releasedSchemaVersion || !hasTenancyTable(t, path) {
		t.Fatalf("a new file: user_version %d, tenancy table %v; want %d and true", v, hasTenancyTable(t, path), releasedSchemaVersion)
	}
	if got, err := s.Tenancy(); err != nil || got != 0 {
		t.Fatalf("a new file's tenancy = %d, %v; want 0", got, err)
	}
	if err := s.RaiseTenancy(1); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if days, err := openAsAnEarlierRelease(t, path); err != nil || len(days) != 0 {
		t.Fatalf("an earlier release opening a one-tenant file: days %v, %v; want none and no error", days, err)
	}

	s = openAt(t, path, testOpts(c))
	if err := s.RaiseTenancy(2); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if v := userVersion(t, path); v != tenantsSchemaVersion {
		t.Fatalf("user_version after a second tenant = %d, want %d", v, tenantsSchemaVersion)
	}
	if _, err := openAsAnEarlierRelease(t, path); err == nil {
		t.Fatal("an earlier release opened a file that may hold a second tenant's records")
	}
	again := openAt(t, path, testOpts(c))
	if got, err := again.Tenancy(); err != nil || got != 2 {
		t.Fatalf("tenancy after a reopen = %d, %v; want 2", got, err)
	}
	if v := userVersion(t, path); v != tenantsSchemaVersion {
		t.Fatalf("user_version after a reopen = %d, want %d", v, tenantsSchemaVersion)
	}
}

// A file an earlier release wrote (version 2, no tenancy record) gets the
// record when this build opens it, and keeps its version.
func TestTenancyRecordIsAddedWithoutChangingTheVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ux.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s := openAt(t, path, testOpts(newClock(day0)))
	if v := userVersion(t, path); v != 2 || !hasTenancyTable(t, path) {
		t.Fatalf("user_version %d, tenancy table %v; want 2 and true", v, hasTenancyTable(t, path))
	}
	if got, err := s.Tenancy(); err != nil || got != 0 {
		t.Fatalf("tenancy = %d, %v; want 0", got, err)
	}
}

// A file above the tenants schema version came from a later layout and is
// refused.
func TestTenancyRecordRefusesAFileAboveTheTenantsSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ux.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, tenantsSchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if s, err := Open(path, testOpts(newClock(day0))); err == nil {
		s.Close()
		t.Fatal("a file above the tenants schema version was opened")
	}
}

// The tenants mark is a number no layout uses: a layout change that took it
// would open a file marked for tenants, still in the older layout, as if it
// had been migrated.
//
//	CGO_ENABLED=0 go test -run 'TestTheTenantsMarkIsAboveTheLayout' ./internal/server/uxstore/
func TestTheTenantsMarkIsAboveTheLayout(t *testing.T) {
	if tenantsSchemaVersion <= schemaVersion {
		t.Fatalf("tenantsSchemaVersion %d is not above schemaVersion %d", tenantsSchemaVersion, schemaVersion)
	}
}
