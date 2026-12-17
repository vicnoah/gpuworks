package store

import "gorm.io/gorm"

// A node's deletion deletes its model copies and its image versions by
// node_id, and the unique indexes of both tables put node_id after other
// columns (third in idx_mf, second in idx_image_node), so without an index
// of its own each of those statements reads the whole table: models ×
// nodes and image versions × nodes rows (ADR 0138 decision 9). Rows are
// written when a download, an eviction or an image listing changes, never
// by a heartbeat, so the extra index costs no hot path.
//
// Both indexes are partial, WHERE node_id > 0, and SQLite uses a partial
// index only for a statement that states that term itself: the node
// deletion does (nodeRowsOf), and no other statement's plan changes (the
// ones that skip shared storage's rows say node_id <> 0, which does not
// match). An index over every row did change them: the planner took the
// storage readers' count (model_files.node_id = 0) off idx_mf_shared_path
// onto the node index, with a temporary B-tree for its GROUP BY.

// createModelFileNodeIndex indexes model_files by node_id, for the rows
// of a node (not a shared storage's, node_id 0).
func createModelFileNodeIndex(db *gorm.DB) error {
	if !db.Migrator().HasTable(&ModelFile{}) {
		return nil
	}
	return db.Exec("CREATE INDEX IF NOT EXISTS idx_model_files_node ON model_files(node_id) WHERE node_id > 0").Error
}

// createImageNodeNodeIndex indexes image_nodes by node_id, for the rows
// of a node.
func createImageNodeNodeIndex(db *gorm.DB) error {
	if !db.Migrator().HasTable(&ImageNode{}) {
		return nil
	}
	return db.Exec("CREATE INDEX IF NOT EXISTS idx_image_nodes_node ON image_nodes(node_id) WHERE node_id > 0").Error
}
