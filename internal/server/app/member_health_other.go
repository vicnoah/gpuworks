//go:build !linux || !dqlite

package app

import (
	"context"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
)

// memberHealthAnswers is nil without the cluster runtime: no server is a
// member, and /api/v1/healthz is the server's health alone.
func (a *App) memberHealthAnswers() func(context.Context) dto.MemberAnswers { return nil }
