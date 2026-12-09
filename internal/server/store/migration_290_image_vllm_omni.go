package store

import "gorm.io/gorm"

func migrateImageVLLMOmni(db *gorm.DB) error {
	m := db.Migrator()
	if !m.HasTable(&Image{}) {
		return nil
	}
	for _, column := range []string{"VLLMOmni", "RegistryDigest"} {
		if !m.HasColumn(&Image{}, column) {
			if err := m.AddColumn(&Image{}, column); err != nil {
				return err
			}
		}
	}
	if !m.HasIndex(&Image{}, "RegistryDigest") {
		return m.CreateIndex(&Image{}, "RegistryDigest")
	}
	return nil
}
