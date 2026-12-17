package store

import "gorm.io/gorm"

func migrateImageDGPUMemoryQuota(db *gorm.DB) error {
	m := db.Migrator()
	if !m.HasTable(&Image{}) || m.HasColumn(&Image{}, "DGPUSupported") {
		return nil
	}
	return m.AddColumn(&Image{}, "DGPUSupported")
}
