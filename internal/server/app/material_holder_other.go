//go:build !linux || !dqlite

package app

import "gpuworks.ai/gpuworks/internal/server/memberdata"

// materialHolder is nil on a server without the cluster runtime: every
// material file is on its own disk.
func (a *App) materialHolder(bool) memberdata.Holder { return nil }
