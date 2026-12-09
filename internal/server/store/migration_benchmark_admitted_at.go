package store

import "gorm.io/gorm"

// addBenchmarkRunAdmittedAt adds when a run left the queue (ADR 0124
// decision 8). Existing rows stay null, which reads as unknown: there is no
// true value to fill in. The column is added as the run's shape before
// migration 272 declares it (migration_owned_shapes.go).
func addBenchmarkRunAdmittedAt(db *gorm.DB) error {
	run := &benchmarkRunBeforeTenants{}
	if !db.Migrator().HasTable(run) || db.Migrator().HasColumn(run, "AdmittedAt") {
		return nil
	}
	return db.Migrator().AddColumn(run, "AdmittedAt")
}
