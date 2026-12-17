package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/datafloor"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestReleaseGuardReadsTheSQLiteMarkers ./internal/server/cli/

// markTenancy creates the SQLite database of a data directory with the
// tenancy marker at version.
func markTenancy(t *testing.T, dataDir string, version int) {
	t.Helper()
	st, err := store.Open(filepath.Join(dataDir, "gpuworks.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPluginMarker(extapi.Marker{Name: store.TenancyMarker, Version: version, WrittenBy: "v26.12.1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

// gpuworks upgrade asks releaseGuard before it switches the binary (ADR 0136
// decision 8.3): on a SQLite data directory, a release below the floor is
// refused once the data has had a second tenant, and allowed before; a
// release at the floor is allowed without reading anything; no database is
// no refusal; and a file whose markers cannot be read refuses, since the
// switch is not known to be safe.
func TestReleaseGuardReadsTheSQLiteMarkers(t *testing.T) {
	ctx := context.Background()
	old := datafloor.Release{ID: "v26.11.0"}
	if !datafloor.BelowReleaseFloor(old) {
		t.Fatalf("%s is not below the floor", old.ID)
	}

	two := t.TempDir()
	markTenancy(t, two, datafloor.TenancyReleaseFloorVersion)
	var refusal *messages.ProductError
	if err := (Options{}).releaseGuard(ctx, two, old.ID, ""); !errors.As(err, &refusal) || refusal.Code() != messages.ErrorServerReleaseTooOldForData {
		t.Fatalf("a release below the floor on data with a second tenant = %v, want %s", err, messages.ErrorServerReleaseTooOldForData)
	}
	if err := (Options{}).releaseGuard(ctx, two, datafloor.ReleaseFloor, ""); err != nil {
		t.Fatalf("the floor release = %v", err)
	}

	one := t.TempDir()
	markTenancy(t, one, datafloor.TenancyReleaseFloorVersion-1)
	if err := (Options{}).releaseGuard(ctx, one, old.ID, ""); err != nil {
		t.Fatalf("one tenant = %v", err)
	}

	if err := (Options{}).releaseGuard(ctx, t.TempDir(), old.ID, ""); err != nil {
		t.Fatalf("no database = %v", err)
	}

	unreadable := t.TempDir()
	if err := os.WriteFile(filepath.Join(unreadable, "gpuworks.db"), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Options{}).releaseGuard(ctx, unreadable, old.ID, ""); err == nil {
		t.Fatal("a release below the floor was allowed on markers that cannot be read")
	}
}
