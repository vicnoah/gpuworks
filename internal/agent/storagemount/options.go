package storagemount

import "gpuworks.ai/gpuworks/internal/storagerules"

// ValidateOptions checks a comma separated NFS mount option string against the
// rules the server also applies when a storage is saved, and returns it
// normalized (see storagerules.ValidateMountOptions).
func ValidateOptions(opts string) (string, error) {
	return storagerules.ValidateMountOptions(opts)
}
