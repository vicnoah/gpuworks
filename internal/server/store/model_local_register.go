package store

import (
	"errors"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
)

// RegisterLocalModel creates or updates a local model and its registered file
// atomically. The filesystem path is never moved or copied.
func (s *Store) RegisterLocalModel(m *Model, ref FileRef, path string, sizeBytes int64) (*Model, *ModelFile, error) {
	return s.registerLocalModel(m, ref, path, sizeBytes, true)
}

// RegisterLocalModelKeepingMetadata adopts an explicitly selected directory
// without erasing metadata committed by an earlier registration.
func (s *Store) RegisterLocalModelKeepingMetadata(m *Model, ref FileRef, path string, sizeBytes int64) (*Model, *ModelFile, error) {
	return s.registerLocalModel(m, ref, path, sizeBytes, false)
}

func (s *Store) registerLocalModel(m *Model, ref FileRef, path string, sizeBytes int64, updateMetadata bool) (*Model, *ModelFile, error) {
	normalizeModelIdentity(m)
	ref = s.resolveRef(ref)
	storageID, nodeID := ref.StorageID, ref.NodeID
	var out Model
	var mf ModelFile
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var existing Model
		err := modelIdentityQuery(tx, m).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if err := tx.Create(m).Error; err != nil {
				return err
			}
			out = *m
		} else if err != nil {
			return err
		} else if updateMetadata {
			m.ID = existing.ID
			if err := tx.Model(&existing).Updates(map[string]any{
				"name": m.Name, "arch": m.Arch, "quant_label": m.QuantLabel,
				"weight_bytes": m.WeightBytes, "dtype": m.Dtype, "meta": m.Meta, "image_id": m.ImageID,
				"readme": m.README, "logo_path": m.LogoPath, "origin_created_at": m.OriginCreatedAt,
				"origin_updated_at": m.OriginUpdatedAt, "context_length": m.ContextLength, "precision": m.Precision,
			}).Error; err != nil {
				return err
			}
			out = existing
			if err := tx.First(&out, out.ID).Error; err != nil {
				return err
			}
		} else {
			out = existing
		}
		if err := tx.Where("model_id = ? AND storage_id = ? AND node_id = ?", out.ID, storageID, nodeID).First(&mf).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			mf = ModelFile{ModelID: out.ID, StorageID: storageID, NodeID: nodeID, Path: path, State: proto.MFRegistered, Acquisition: proto.ModelAcquireRegistered, SizeBytes: sizeBytes, Downloaded: sizeBytes}
			if err := tx.Create(&mf).Error; err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else {
			if err := tx.Model(&mf).Updates(map[string]any{"path": path, "state": proto.MFRegistered, "acquisition": proto.ModelAcquireRegistered, "size_bytes": sizeBytes, "downloaded": sizeBytes, "message": ""}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	s.Bus.PublishChange("model", uintKey(out.ID), "local_registered")
	s.publishModelFile(mf.ID, proto.MFRegistered)
	return &out, &mf, nil
}
