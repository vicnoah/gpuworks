package store

import (
	"errors"

	"gpuworks.ai/gpuworks/internal/storagerules"
)

// ErrMountOptionsTooLong is a storage whose effective mount options are
// longer than a node's report holds (storagerules.MaxEffectiveMountOptionsLen):
// only one saved before its options were limited has them, and its nodes
// report none for it.
var ErrMountOptionsTooLong = errors.New("the storage's mount options are longer than a node's report holds")

// ComparableMountOptions is what an agent passes to mount -o for the
// storage's options now, defaults included: the value a node's reported
// StorageNodeState.MountOptions is compared with (ADR 0116).
// ErrMountOptionsTooLong when no report can hold it.
func (s *Storage) ComparableMountOptions() (string, error) {
	wanted, err := storagerules.EffectiveMountOptions(s.MountOptions)
	if err != nil {
		return "", err
	}
	if len(wanted) > storagerules.MaxEffectiveMountOptionsLen {
		return "", ErrMountOptionsTooLong
	}
	return wanted, nil
}
