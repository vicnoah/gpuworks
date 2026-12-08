package store

import (
	"errors"

	"gpuworks.ai/gpuworks/internal/proto"
)

// SyncingPeerModelFiles lists the node rows that a peer copy has left
// syncing. A controller term takes over the ones that no copy of its own
// drives, because the copy that wrote them belonged to an earlier term or to
// a process that is gone. The state index keeps the query cheap: the rows in
// flight are few, however large the fleet is.
func (s *Store) SyncingPeerModelFiles() ([]ModelFile, error) {
	var rows []ModelFile
	err := s.db.Where("state = ? AND acquisition = ? AND node_id <> 0", proto.MFSyncing, proto.ModelAcquirePeer).Order("id asc").Find(&rows).Error
	return rows, err
}

// ResumeModelSyncIfActive records that a new coordinator resumes the peer
// copy the row still names. It is the conditional form of BeginModelSync: it
// writes only while the row is syncing under transferID, so a verdict the
// target reported after the caller read the row is not overwritten, and it
// keeps the counters, which describe what the target's receiver of that
// attempt has already received.
func (s *Store) ResumeModelSyncIfActive(ref FileRef, transferID string, sourceNodeID uint, expectedBytes int64, rate int) (bool, error) {
	if transferID == "" || rate < 0 {
		return false, errors.New("a model sync attempt identity and a nonnegative rate are required")
	}
	ref = s.resolveRef(ref)
	var row ModelFile
	if err := refQuery(s.db, ref).First(&row).Error; err != nil {
		return false, err
	}
	updates := map[string]any{"acquisition": proto.ModelAcquirePeer, "transfer_source_node_id": sourceNodeID, "rate_limit": rate, "rate_bps": 0, "message": "", "transfer_error_code": ""}
	if expectedBytes > 0 {
		updates["size_bytes"] = expectedBytes
	}
	res := s.db.Model(&ModelFile{}).Where("id = ? AND state = ? AND transfer_id = ?", row.ID, proto.MFSyncing, transferID).Updates(updates)
	if res.Error == nil && res.RowsAffected > 0 {
		s.publishModelFile(row.ID, proto.MFSyncing)
	}
	return res.RowsAffected > 0, res.Error
}
