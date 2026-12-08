package store

import "gorm.io/gorm"

// addInstanceFailedAt records when an instance became failed. A row that
// failed before it stays NULL; planning.Unrecovered then reads its last
// update instead, as it did before the column existed.
func addInstanceFailedAt(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Instance{}) || db.Migrator().HasColumn(&Instance{}, "FailedAt") {
		return nil
	}
	return db.Migrator().AddColumn(&Instance{}, "FailedAt")
}
