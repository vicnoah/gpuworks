//go:build linux && dqlite

package store

import (
	"context"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
)

// Run with the clustered engine's tags (make test-dqlite-engine):
//
//	CGO_ENABLED=0 GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> go test -tags dqlite,nosqlite3,tenantguard -run TestReplicatedMarkerReadReportsAFailedLookup ./internal/server/store/

// The read-only marker read of a replicated database (ReadPluginMarkersWith)
// looks the marker table up on the replicated handle: a lookup that fails is
// an error, not a database without markers, so the checks that refuse
// unreadable markers refuse. On a handle that reads, the markers serve
// wrote are there.
func TestReplicatedMarkerReadReportsAFailedLookup(t *testing.T) {
	ctx := dqliteTestContext(t)
	_, path := singleMember(t)
	st, err := OpenRuntimeWith(ctx, path, bus.New(), OpenOptions{Backend: ReplicatedBackend()})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if markers, err := readStoredPluginMarkers(st.db.WithContext(ctx)); err != nil || len(markers) == 0 {
		t.Fatalf("markers of the replicated database = %+v, %v", markers, err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if markers, err := readStoredPluginMarkers(st.db.WithContext(gone)); err == nil {
		t.Fatalf("a lookup that could not run read as markers %+v", markers)
	}
}
