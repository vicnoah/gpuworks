//go:build linux && dqlite

package cli

import (
	"context"
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/datafloor"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the clustered engine's tags (make test-dqlite-engine):
//
//	CGO_ENABLED=0 GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> go test -tags dqlite,nosqlite3,tenantguard -run TestReleaseGuardOfAReplicatedBuildReadsTheSQLiteItConverts ./internal/server/cli/

// A build that serves the replicated database upgrading an installation
// still on SQLite (the upgrade that converts it, docs/adr/0093 amendment
// R4) reads the markers of that SQLite file, which its own maintenance
// opens refuse to open: a release below the floor is refused for a second
// tenant and allowed for one, and neither answer is the refusal that asks
// for the conversion this upgrade is about to run.
func TestReleaseGuardOfAReplicatedBuildReadsTheSQLiteItConverts(t *testing.T) {
	useServedBackend(t)
	ctx := context.Background()
	old := "v26.11.0"

	two := t.TempDir()
	markTenancy(t, two, datafloor.TenancyReleaseFloorVersion)
	if _, err := (Options{}).readPluginMarkers(&pluginPaths{db: two + "/gpuworks.db"}); !errors.As(err, new(*store.SQLiteConversionRequiredError)) {
		t.Fatalf("the served backend's read of a SQLite installation = %v, want the conversion refusal", err)
	}
	var refusal *messages.ProductError
	if err := (Options{}).releaseGuard(ctx, two, old, ""); !errors.As(err, &refusal) || refusal.Code() != messages.ErrorServerReleaseTooOldForData {
		t.Fatalf("a release below the floor on SQLite data with a second tenant = %v, want %s", err, messages.ErrorServerReleaseTooOldForData)
	}

	one := t.TempDir()
	markTenancy(t, one, datafloor.TenancyReleaseFloorVersion-1)
	if err := (Options{}).releaseGuard(ctx, one, old, ""); err != nil {
		t.Fatalf("a release below the floor on SQLite data with one tenant = %v", err)
	}
}
