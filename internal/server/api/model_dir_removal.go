package api

import (
	"context"
	"errors"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Deleting a model's files removes its directory only when the directory is
// that model's alone. A directory GPUWorks wrote - a download, a copy, a
// cache - is. A directory an operator registered or imported is when it still
// inspects as one complete model: a forced registration may have taken a
// parent directory that holds other models, and removing it would take them
// along. Such a directory is unregistered and its files are kept. Only an
// agent that answers the inspection may remove one: an older agent on the
// node, or on the storage writer picked for the removal, cannot tell, so the
// deletion asks for an upgrade instead of guessing.

// dirRemoval is what deleting a model's files does to its directory.
type dirRemoval int

const (
	// removeDir removes the directory with the record.
	removeDir dirRemoval = iota
	// keepDir drops the record and keeps the files (files_kept).
	keepDir
	// dirGone drops the record: the directory is no longer there.
	dirGone
)

// operatorDirectory reports whether file is a directory an operator chose,
// registered or imported, that may still be on disk.
func operatorDirectory(file *store.ModelFile) bool {
	return (file.Acquisition == proto.ModelAcquireRegistered || file.Acquisition == proto.ModelAcquireImported) && file.State != proto.MFAbsent
}

// operatorDirRemoval inspects an operator's directory dir on nodeUUID;
// storageID, when not 0, names the storage mount dir lies under. A directory
// that still inspects as one complete model is removed, one that does not is
// kept, and one that is no longer there leaves only the record to drop. An
// agent without the inspection answers AGENT_UPGRADE_REQUIRED (errors.Is
// proto.ErrRPCUnknownMethod still holds), and nothing is removed.
func (a *apiHandlers) operatorDirRemoval(ctx context.Context, nodeUUID, dir string, storageID uint) (dirRemoval, error) {
	in, err := a.inspectModelDir(ctx, nodeUUID, dir, storageID)
	if errors.Is(err, proto.ErrPathNotFound) {
		return dirGone, nil
	}
	if err != nil {
		return keepDir, err
	}
	if in.Complete() {
		return removeDir, nil
	}
	return keepDir, nil
}

// storageOperatorDirRemoval is operatorDirRemoval for row on a shared
// storage, through the first online writer whose agent can inspect: the node
// returned is the one to remove the directory through, so the check and the
// removal see the same mount. With no such writer it returns the last refusal,
// AGENT_UPGRADE_REQUIRED when every writer is older.
func (a *apiHandlers) storageOperatorDirRemoval(ctx context.Context, storage *store.Storage, row *store.ModelFile) (*store.Node, dirRemoval, error) {
	writers, err := a.onlineStorageNodes(storage, true)
	if err != nil {
		return nil, keepDir, err
	}
	if a.d.CallNode == nil {
		return nil, keepDir, productError(ErrorNodeRPCUnavailable, "node RPC is not configured", nil)
	}
	if len(writers) == 0 {
		return nil, keepDir, productError(ErrorStorageNotWritable, "no online node can write to storage "+storage.Name, map[string]any{"storage": storage.Name})
	}
	var refusal error
	for _, node := range writers {
		state, err := a.d.Store.StorageNodeStateFor(storage.ID, node.ID)
		if err != nil {
			refusal = err
			continue
		}
		host, ok := store.SharedHostPath(state.Path, row.Path)
		if !ok {
			refusal = productError(ErrorStorageUnavailableOnNode, "cannot resolve the model directory on the storage's write node",
				map[string]any{"storage": storage.Name, "node": node.UUID})
			continue
		}
		removal, err := a.operatorDirRemoval(ctx, node.UUID, host, storage.ID)
		if errors.Is(err, proto.ErrRPCUnknownMethod) {
			refusal = err
			continue
		}
		return node, removal, err
	}
	return nil, keepDir, refusal
}
