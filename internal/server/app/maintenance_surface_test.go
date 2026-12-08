package app_test

import (
	"context"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A separately built server's extra commands open the database through
// cli.Env.OpenMaintenanceStore and tell its refusals apart with errors.As
// (docs/adr/0107). This test names what they match, so renaming or removing
// one of these is a visible contract change.
func TestMaintenanceOpenSurface(t *testing.T) {
	var (
		_ func() store.RuntimeBackend                                                      = app.ServingBackend
		_ func(context.Context, string, *bus.Bus, store.OpenOptions) (*store.Store, error) = store.OpenMaintenance
		_ func(string, store.RuntimeBackend) error                                         = store.CheckMaintenanceDatabase
		_ error                                                                            = (*store.NoDatabaseError)(nil)
		_ error                                                                            = (*store.DatabaseOwnerError)(nil)
		_ error                                                                            = (*store.DatabaseInUseError)(nil)
		_ error                                                                            = (*store.ClusterMemberDatabaseError)(nil)
		_ error                                                                            = (*store.ReplicatedDatabaseError)(nil)
		_ error                                                                            = (*store.SQLiteConversionRequiredError)(nil)
	)
	_ = app.ServingBackend().Replicated()
}
