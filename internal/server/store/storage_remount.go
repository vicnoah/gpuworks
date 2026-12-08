package store

// LiveReadersByNode counts, per node, the live instances that read a shared
// storage's files through its mount (ADR 0116 decision 4). One query for the
// storage, grouped by node: a shared storage's files have one row with
// node_id = 0 (ADR 0034), which the partial index idx_mf_shared_path
// covers; an nfs_cache node's cache rows are local copies that do not go
// through the mount and are not counted.
func (s *Store) LiveReadersByNode(storageID uint) (map[uint]int, error) {
	var rows []struct {
		NodeID    uint
		Instances int
	}
	if err := liveReads(s.reader()).
		Where("model_files.storage_id = ? AND model_files.node_id = 0", storageID).
		Select("instances.node_id AS node_id, COUNT(DISTINCT instances.id) AS instances").
		Group("instances.node_id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[uint]int, len(rows))
	for _, row := range rows {
		out[row.NodeID] = row.Instances
	}
	return out, nil
}
