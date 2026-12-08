package store

import "gorm.io/gorm"

// addBenchmarkRunAdmittedAt adds when a run left the queue (ADR 0124
// decision 8). Existing rows stay null, which reads as unknown: there is no
// true value to fill in.
func addBenchmarkRunAdmittedAt(db *gorm.DB) error {
	if !db.Migrator().HasTable(&BenchmarkRun{}) || db.Migrator().HasColumn(&BenchmarkRun{}, "AdmittedAt") {
		return nil
	}
	return db.Migrator().AddColumn(&BenchmarkRun{}, "AdmittedAt")
}
