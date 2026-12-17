package app

import (
	"fmt"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// tenancyFile is a standalone data file with a tenancy record
// (sqliteutil.TenancyTableDDL): ux.db and stats.db.
type tenancyFile struct {
	name string
	file interface {
		Tenancy() (int, error)
		RaiseTenancy(version int) error
	}
}

// checkDataFileTenancy refuses a start whose standalone files were written
// under a higher tenancy version than the main database's markers hold, and
// otherwise records that version in each (ADR 0094 decision 7.4). The files
// are not in the main database's snapshot: after a restore from before a
// tenant was created, they may hold another tenant's records under ids the
// restored database gives out again, so the start is refused until the file
// is moved aside (docs/how-to/upgrade-and-compatibility.md).
func checkDataFileTenancy(markers []extapi.Marker, files ...tenancyFile) error {
	database := 0
	for _, m := range markers {
		if m.Name == store.TenancyMarker {
			database = m.Version
		}
	}
	for _, f := range files {
		version, err := f.file.Tenancy()
		if err != nil {
			return fmt.Errorf("read the tenancy record of %s: %w", f.name, err)
		}
		if version > database {
			return messages.NewProductError(messages.ErrorDataFileAheadOfDatabase,
				fmt.Sprintf("%s was written under tenancy version %d, but the database is at %d: it was restored from an older snapshot; move %s aside and start again", f.name, version, database, f.name),
				map[string]any{"file": f.name, "version": version, "database_version": database})
		}
	}
	if database == 0 {
		return nil
	}
	for _, f := range files {
		if err := f.file.RaiseTenancy(database); err != nil {
			return fmt.Errorf("record the tenancy of %s: %w", f.name, err)
		}
	}
	return nil
}
