package store

import "gorm.io/gorm"

// addNodeHostSystemUUID adds the firmware system UUID of each node's
// machine (Node.HostSystemUUID). Existing nodes start empty and fill in at
// their agent's next hello; an agent that cannot read it leaves it empty.
func addNodeHostSystemUUID(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Node{}) || db.Migrator().HasColumn(&Node{}, "HostSystemUUID") {
		return nil
	}
	return db.Migrator().AddColumn(&Node{}, "HostSystemUUID")
}

// addNodeHostSystemUUIDIndex indexes nodes.host_system_uuid (migration 316) so
// cross-source conflict fallback for serial-less cards performs an index seek
// instead of scanning the nodes table on every status report.
func addNodeHostSystemUUIDIndex(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Node{}) {
		return nil
	}
	return db.Exec("CREATE INDEX IF NOT EXISTS idx_nodes_host_system_uuid ON nodes (host_system_uuid)").Error
}
