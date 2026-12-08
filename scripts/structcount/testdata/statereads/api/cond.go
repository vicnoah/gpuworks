package api

import "gpuworks.ai/gpuworks/internal/server/store"

// A literal of the entity through its package is a read; dto.User's in
// user.go is not.
func cond() any { return &store.User{LockedAt: nil} }
