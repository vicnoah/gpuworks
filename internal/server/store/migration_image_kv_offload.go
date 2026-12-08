package store

import "gorm.io/gorm"

// migrateImageKVOffload adds the image's KV offload declaration (ADR 0098).
// Every existing row starts with nothing declared, which is the behaviour it
// had; the next catalog sync writes what the image manifest declares.
func migrateImageKVOffload(db *gorm.DB) error {
	m := db.Migrator()
	if !m.HasTable(&Image{}) {
		return nil
	}
	for _, column := range []string{"KVMemoryTier", "KVDiskTier", "KVNeedsHMAOff", "KVDiskMinKernel"} {
		if m.HasColumn(&Image{}, column) {
			continue
		}
		if err := m.AddColumn(&Image{}, column); err != nil {
			return err
		}
	}
	return nil
}
