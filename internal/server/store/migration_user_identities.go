package store

import "gorm.io/gorm"

// addUserIdentities creates user_identities and adds users.disabled_at
// (ADR 0085), in their shape before ADR 0094 (migration_account_shapes.go).
// No row is backfilled: every existing user is enabled and no user has an
// external identity yet.
func addUserIdentities(db *gorm.DB) error {
	if !db.Migrator().HasTable(&User{}) {
		return nil
	}
	if !db.Migrator().HasColumn(&User{}, "DisabledAt") {
		if err := db.Migrator().AddColumn(&User{}, "DisabledAt"); err != nil {
			return err
		}
	}
	return db.AutoMigrate(&userIdentitiesV252{})
}
