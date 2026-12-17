package store

import (
	"errors"

	"gorm.io/gorm"
)

// LocalModelAtNodePath returns the local model already registered at a
// node's path, the oldest when more than one is, or ErrNotFound. Registering
// the same path again refreshes that model's metadata, so it keeps the model
// ID it was registered under.
//
// Only registering a directory reads it, an operator's action. No index
// this statement can use leads with model_files.node_id (idx_model_files_node
// is partial, node_id > 0), so the plan walks the local models
// (idx_model_lookup, source) and looks each one's files up by idx_mf
// (model_id); it reads neither table whole.
func (s *Store) LocalModelAtNodePath(nodeID uint, path string) (*Model, error) {
	var m Model
	err := s.db.Model(&Model{}).
		Joins("JOIN model_files ON model_files.model_id = models.id").
		Where("model_files.node_id = ? AND model_files.path = ? AND models.source = ?", nodeID, path, "local").
		Order("models.id").First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}
