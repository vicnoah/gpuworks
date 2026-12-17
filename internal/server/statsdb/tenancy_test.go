package statsdb

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// releasedSchemaVersion is the newest stats.db schema version the releases
// from before the tenancy record read (v26.12.0 and later): their
// initSchema refuses a file whose PRAGMA user_version is above it with
// ErrNewerSchema, and they read no table by enumeration.
const releasedSchemaVersion = 4

// writeV4File writes stats.db as schema version 4 left it.
func writeV4File(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := append(append(append(append([]string{}, schemaV1...), schemaV2...), schemaV3...), schemaV4...)
	for _, stmt := range append(stmts, `PRAGMA user_version = 4`) {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

func fileVersion(t *testing.T, path string) int {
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
	return v
}

// openAsAnEarlierRelease applies the version check of a release from
// before the tenancy record.
func openAsAnEarlierRelease(t *testing.T, path string) error {
	t.Helper()
	if v := fileVersion(t, path); v > releasedSchemaVersion {
		return fmt.Errorf("%w (schema %d, this release reads %d)", ErrNewerSchema, v, releasedSchemaVersion)
	}
	return nil
}

// A version 4 file gets the tenancy record without changing its version, so
// an earlier release still opens it while the main database has one tenant;
// from the second tenant on it is marked tenantsSchemaVersion, which an
// earlier release refuses and this build opens (ADR 0136 decision 8.2).
//
//	CGO_ENABLED=0 go test -run 'TestTenancyRecord' ./internal/server/statsdb/
func TestTenancyRecordKeepsTheFileOpenableUntilASecondTenant(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stats.db")
	writeV4File(t, path)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Tenancy(); err != nil || got != 0 {
		t.Fatalf("a version 4 file's tenancy = %d, %v; want 0", got, err)
	}
	if err := s.RaiseTenancy(1); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, path); v != releasedSchemaVersion {
		t.Fatalf("user_version with one tenant = %d, want %d", v, releasedSchemaVersion)
	}
	if err := openAsAnEarlierRelease(t, path); err != nil {
		t.Fatalf("an earlier release refused a one-tenant file: %v", err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RaiseTenancy(2); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, path); v != tenantsSchemaVersion {
		t.Fatalf("user_version after a second tenant = %d, want %d", v, tenantsSchemaVersion)
	}
	if err := openAsAnEarlierRelease(t, path); !errors.Is(err, ErrNewerSchema) {
		t.Fatalf("an earlier release opening a two-tenant file = %v, want ErrNewerSchema", err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if got, err := again.Tenancy(); err != nil || got != 2 {
		t.Fatalf("tenancy after a reopen = %d, %v; want 2", got, err)
	}
}

// A file above the tenants schema version came from a later layout and is
// refused.
func TestTenancyRecordRefusesAFileAboveTheTenantsSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stats.db")
	writeV4File(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, tenantsSchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if s, err := Open(path); !errors.Is(err, ErrNewerSchema) {
		if err == nil {
			_ = s.Close()
		}
		t.Fatalf("a file above the tenants schema version = %v, want ErrNewerSchema", err)
	}
}

// The tenants mark is a number no layout uses: a layout change that took it
// would open a file marked for tenants, still in the older layout, as if it
// had been migrated.
//
//	CGO_ENABLED=0 go test -run 'TestTheTenantsMarkIsAboveTheLayout' ./internal/server/statsdb/
func TestTheTenantsMarkIsAboveTheLayout(t *testing.T) {
	if tenantsSchemaVersion <= schemaVersion {
		t.Fatalf("tenantsSchemaVersion %d is not above schemaVersion %d", tenantsSchemaVersion, schemaVersion)
	}
}
