package store

import "gorm.io/gorm"

// addInstanceEventNodeUUID adds the node an instance entry was written on
// (InstanceEvent.NodeUUID). Existing rows stay empty: which node each was
// written on is not recorded anywhere, and EventNodes fills what the live
// instances still say when the rows are read instead of copying a guess into
// history.
func addInstanceEventNodeUUID(db *gorm.DB) error {
	if !db.Migrator().HasTable(&InstanceEvent{}) || db.Migrator().HasColumn(&InstanceEvent{}, "NodeUUID") {
		return nil
	}
	return db.Migrator().AddColumn(&InstanceEvent{}, "NodeUUID")
}
