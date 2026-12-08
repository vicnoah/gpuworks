package store

import "gorm.io/gorm"

// addStorageNodeMountOptions adds the options a node reports it mounted a
// storage with to its node state (ADR 0116). Existing rows are empty: the
// options are not known until the node mounts the storage again.
func addStorageNodeMountOptions(db *gorm.DB) error {
	if !db.Migrator().HasTable(&StorageNodeState{}) || db.Migrator().HasColumn(&StorageNodeState{}, "MountOptions") {
		return nil
	}
	return db.Migrator().AddColumn(&StorageNodeState{}, "MountOptions")
}
