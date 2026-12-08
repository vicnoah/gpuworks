//go:build !linux || !dqlite

package app

import "context"

// sendMemberFile is Host.SendMemberFile on a server without the cluster
// runtime.
func (a *App) sendMemberFile(context.Context, uint64, string, string, string, func(int64, int64)) error {
	return ErrNotClusterMember
}
