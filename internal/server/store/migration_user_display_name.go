package store

import "gorm.io/gorm"

// userDisplayNameColumn is users.display_name as migration 295 adds it (ADR
// 0135 decision 1): empty for none on every existing row, and at most 128
// characters, the limit of displayname.Clean. SQLite's length() counts
// characters of text, as the rule does. The CHECK added with the column is
// tested against the rows already there, all empty, which passes.
const userDisplayNameColumn = "`display_name` text NOT NULL DEFAULT '' CONSTRAINT `chk_users_display_name` CHECK (length(display_name) <= 128)"

// addUserDisplayName adds the display name to users. A column already there
// was added by an earlier run and is left alone; a database without users
// has no account to name.
func addUserDisplayName(db *gorm.DB) error {
	m := db.Migrator()
	if !m.HasTable("users") || m.HasColumn("users", "display_name") {
		return nil
	}
	return db.Exec("ALTER TABLE `users` ADD COLUMN " + userDisplayNameColumn).Error
}
