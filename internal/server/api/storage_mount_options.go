package api

import (
	"errors"
	"fmt"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// storageCheckMountOptions is the id of the check that a node's mount of a
// storage has the storage's options now (ADR 0116).
const storageCheckMountOptions = "mount_options"

// mountOptionsCheck compares what a node reported it mounted a storage with
// against the storage's options now, with the agent's defaults: both sides
// go through storagerules.EffectiveMountOptions (Storage.ComparableMountOptions), so a storage whose options
// were never changed is never reported outdated. state is the node's last
// report, nil when it has none; existing is a node that uses a mount already
// there, which the agent neither mounts nor unmounts.
func mountOptionsCheck(storage *store.Storage, existing, online bool, state *store.StorageNodeState) dto.StorageNodeCheck {
	check := dto.StorageNodeCheck{ID: storageCheckMountOptions}
	skip := func(code, fallback string) dto.StorageNodeCheck {
		check.Status, check.Message = proto.CheckSkip, &dto.ProductMessage{Code: code, Message: fallback}
		return check
	}
	switch {
	case (storage.Type != proto.StorageNFS && storage.Type != proto.StorageNFSCache) || existing:
		check.Status = proto.CheckNA
		return check
	case !online:
		return skip(messages.CheckStorageMountOptionsNodeOffline, "the node is offline; only its last report is known")
	case state == nil || state.State != proto.StorageStateReady:
		return skip(messages.CheckStorageMountOptionsNotMounted, "the storage is not mounted on the node")
	case state.MountOptions == "":
		return skip(messages.CheckStorageMountOptionsUnknown, "the node did not report the options it mounted the storage with")
	}
	wanted, err := storage.ComparableMountOptions()
	if errors.Is(err, store.ErrMountOptionsTooLong) {
		// Saved before the options were limited: what a node could report
		// would be cut off, so there is nothing to compare with.
		return skip(messages.CheckStorageMountOptionsUnknown, err.Error())
	}
	if err != nil {
		// The storage's options were validated when saved; a rule tightened
		// since leaves nothing to compare with.
		return skip(messages.CheckStorageMountOptionsUnknown, "the storage's mount options are not valid any more: "+err.Error())
	}
	if state.MountOptions == wanted {
		check.Status = proto.CheckPass
		return check
	}
	check.Status = proto.CheckWarn
	check.Message = &dto.ProductMessage{Code: messages.CheckStorageMountOptionsOutdated,
		Params:  map[string]any{"mounted": state.MountOptions, "wanted": wanted},
		Message: fmt.Sprintf("the node mounted the storage with %s; its options are now %s", state.MountOptions, wanted)}
	return check
}
