package api

import (
	"errors"
	"path"
	"regexp"
	"strings"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Storage request validation: the shape of a storage row and of its node
// targets, shared by create, PATCH and probe.

var storageNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func validateStorage(row *store.Storage) error {
	if !storageNamePattern.MatchString(row.Name) {
		return productError(ErrorStorageNameInvalid, "storage name must be 1-63 lowercase letters, digits or hyphens", map[string]any{"name": row.Name})
	}
	switch row.Type {
	case proto.StorageLocal, proto.StorageSharedDir:
	case proto.StorageNFS, proto.StorageNFSCache:
		// The agent applies the same rules when it mounts (store.CheckNFSSpec).
		switch err := store.CheckNFSSpec(row.Export, row.MountOptions); {
		case errors.Is(err, store.ErrStorageExportInvalid):
			return productError(ErrorStorageExportInvalid, "export must be host:/path", map[string]any{"export": row.Export})
		case err != nil:
			return productError(ErrorStorageOptionsInvalid, "mount options must be a comma separated list of allowed options: "+err.Error(), map[string]any{"detail": err.Error()})
		}
	default:
		return productError(ErrorStorageTypeInvalid, "type must be local, nfs, nfs_cache or shared_dir", map[string]any{"type": row.Type})
	}
	for _, p := range []string{row.Path, row.CachePath} {
		if p != "" && !path.IsAbs(p) {
			return productError(ErrorStoragePathInvalid, "paths must be absolute", map[string]any{"path": p})
		}
		// Only the form is checked here: a PATCH validates the whole row, and a
		// stored path a later denylist covers must not block unrelated edits.
		// validateStoragePaths applies the denylist to submitted paths.
		if p != "" {
			if err := store.CheckStoragePathForm(p); err != nil {
				return productError(ErrorStoragePathInvalid, err.Error(), map[string]any{"path": p})
			}
		}
	}
	if row.Type == proto.StorageSharedDir && row.Path == "" {
		return productError(ErrorStoragePathRequired, "a shared directory needs its path", nil)
	}
	if row.Type == proto.StorageLocal && row.Path == "" {
		// Never the agent's own directory: see store.DefaultLocalStoragePath.
		return productError(ErrorStoragePathRequired, "a local storage needs its directory", nil)
	}
	if row.CacheMaxBytes < 0 {
		return productError(ErrorStorageCacheLimitNegative, "cache_max_bytes must be non-negative", nil)
	}
	return nil
}

// validateSubmittedMountOptions applies the length limit to the options a
// request submits for an NFS storage. validateStorage checks the whole row,
// and a PATCH runs it on stored options too, so the limit, which storages
// saved before it may exceed, is applied only here: on create, and on a
// PATCH that changes the options (ADR 0116 decision 2).
func validateSubmittedMountOptions(row *store.Storage) error {
	if row.Type != proto.StorageNFS && row.Type != proto.StorageNFSCache {
		return nil
	}
	if err := store.CheckSubmittedMountOptions(row.MountOptions); err != nil {
		return productError(ErrorStorageOptionsInvalid, "mount options must be a comma separated list of allowed options: "+err.Error(), map[string]any{"detail": err.Error()})
	}
	return nil
}

func (a *apiHandlers) storageTargets(in []dto.StorageTarget) ([]store.StorageNode, error) {
	out := make([]store.StorageNode, 0, len(in))
	seenNodes := map[uint]bool{}
	for _, target := range in {
		row := store.StorageNode{OverrideOnly: target.OverrideOnly, LabelKey: strings.TrimSpace(target.LabelKey), LabelValue: strings.TrimSpace(target.LabelValue),
			Path: strings.TrimSpace(target.Path), CachePath: strings.TrimSpace(target.CachePath),
			CacheMaxBytes: target.CacheMaxBytes, Existing: target.Existing}
		if row.CacheMaxBytes != nil && *row.CacheMaxBytes < 0 {
			return nil, productError(ErrorStorageCacheLimitNegative, "cache_max_bytes must be non-negative", nil)
		}
		if strings.TrimSpace(target.NodeUUID) != "" && (row.LabelKey != "" || row.LabelValue != "") {
			return nil, productError(ErrorStorageTargetsRequired, "a target must name either a node or a label", nil)
		}
		if strings.TrimSpace(target.NodeUUID) == "" && (row.OverrideOnly || row.Path != "" || row.CachePath != "" || row.CacheMaxBytes != nil || row.Existing) {
			return nil, productError(ErrorStorageTargetsRequired, "node overrides require a node", nil)
		}
		if uuid := strings.TrimSpace(target.NodeUUID); uuid != "" {
			node, err := a.d.Store.NodeByUUID(uuid)
			if err != nil {
				return nil, productError(ErrorStorageTargetsRequired, "unknown node "+uuid, map[string]any{"node": uuid})
			}
			row.NodeID = node.ID
			if seenNodes[node.ID] {
				return nil, productError(ErrorStorageTargetsRequired, "a node may appear only once in targets", map[string]any{"node": node.UUID})
			}
			seenNodes[node.ID] = true
		} else if row.LabelKey == "" {
			return nil, productError(ErrorStorageTargetsRequired, "a target needs a node or a label", nil)
		}
		for _, p := range []string{row.Path, row.CachePath} {
			if p != "" && !path.IsAbs(p) {
				return nil, productError(ErrorStoragePathInvalid, "paths must be absolute", map[string]any{"path": p})
			}
		}
		out = append(out, row)
	}
	return out, nil
}
