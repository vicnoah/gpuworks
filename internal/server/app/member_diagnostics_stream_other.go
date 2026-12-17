//go:build !linux || !dqlite

package app

import (
	"context"
	"io"

	"gpuworks.ai/gpuworks/internal/server/memberdata"
)

// streamMemberBundle has no member to stream from on a server without the
// cluster runtime.
func (a *App) streamMemberBundle(context.Context, uint64, string) (io.ReadCloser, int64, error) {
	return nil, 0, ErrNotClusterMember
}

// routeMembers has no members on a server without the cluster runtime.
func (a *App) routeMembers(context.Context) ([]memberdata.Member, error) {
	return nil, ErrNotClusterMember
}
