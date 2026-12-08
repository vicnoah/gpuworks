package store

import "gorm.io/gorm"

// addDeploymentLaunchConfigChangedAt adds when an edit last changed what a
// deployment's launch reads (ADR 0128 decision 6). Existing rows stay null:
// a configuration saved without a restart before the column existed left no
// record, so no instance of theirs reads as running an earlier one.
func addDeploymentLaunchConfigChangedAt(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Deployment{}) || db.Migrator().HasColumn(&Deployment{}, "LaunchConfigChangedAt") {
		return nil
	}
	return db.Migrator().AddColumn(&Deployment{}, "LaunchConfigChangedAt")
}
