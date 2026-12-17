package store

import "gorm.io/gorm"

// addBatchFileSHA256 adds the digest of a batch file's bytes (ADR 0120
// decision 1). Existing rows stay empty: their bytes are on whichever member
// took them, and that member fills the digest in when it takes them over
// (TakeOverBatchFileDigest); nothing in the database knows it.
func addBatchFileSHA256(db *gorm.DB) error {
	if !db.Migrator().HasTable(&BatchFile{}) || db.Migrator().HasColumn(&BatchFile{}, "SHA256") {
		return nil
	}
	return db.Migrator().AddColumn(&BatchFile{}, "SHA256")
}
