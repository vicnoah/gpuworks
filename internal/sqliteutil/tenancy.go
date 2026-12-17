package sqliteutil

import (
	"database/sql"
	"errors"
	"fmt"
)

// The tenancy record of a standalone database (ux.db, stats.db), ADR 0094
// decision 7.4 as ADR 0136 decision 8.2 makes it: those files are not in
// the main database's snapshot, so the server records in each the highest
// version of the main database's "tenancy" marker the file has been written
// under. A main database whose marker is lower than that (a snapshot
// restored from before a tenant was created) is refused with the file,
// which may hold another tenant's records under ids the restored database
// gives out again.

// TenancyTableDDL creates the one-row tenancy record. It is additive: a file
// gets it whatever its schema version, without changing that version, and a
// release that does not know the table never reads it, so a file that has
// held one tenant's records stays openable by the releases that opened it
// before (RaiseTenancy changes that once a second tenant exists).
const TenancyTableDDL = `CREATE TABLE IF NOT EXISTS tenancy (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	version INTEGER NOT NULL CHECK (version > 0))`

// SecondTenantTenancy is the tenancy version from which the main database
// has had a tenant beside the default one (version 2 of the store's
// "tenancy" marker).
const SecondTenantTenancy = 2

// ReadTenancy is the version db's tenancy record holds, 0 when it holds none
// (no server has opened it since the record was added).
func ReadTenancy(db *sql.DB) (int, error) {
	var v int
	err := db.QueryRow(`SELECT version FROM tenancy WHERE id = 1`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read tenancy record: %w", err)
	}
	return v, nil
}

// RaiseTenancy records version in db's tenancy record unless it holds a
// higher one: the record never goes down. From SecondTenantTenancy on it
// also raises the file's PRAGMA user_version to tenantsSchema, in the same
// transaction, so a release that reads only the schema versions below it
// refuses the file by its own version check: from then on the file may hold
// another tenant's records, which such a release would serve as one
// tenant's. The file's layout does not change; tenantsSchema only marks it.
func RaiseTenancy(db *sql.DB, version, tenantsSchema int) error {
	if version <= 0 {
		return fmt.Errorf("tenancy version %d is not positive", version)
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("write tenancy record: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if version >= SecondTenantTenancy {
		var schema int
		if err := tx.QueryRow(`PRAGMA user_version`).Scan(&schema); err != nil {
			return fmt.Errorf("read schema version: %w", err)
		}
		if schema < tenantsSchema {
			if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, tenantsSchema)); err != nil {
				return fmt.Errorf("write schema version: %w", err)
			}
		}
	}
	if _, err := tx.Exec(`INSERT INTO tenancy (id, version) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET version = max(version, excluded.version)`, version); err != nil {
		return fmt.Errorf("write tenancy record: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("write tenancy record: %w", err)
	}
	return nil
}
