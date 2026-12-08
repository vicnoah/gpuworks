//go:build linux && dqlite

package cluster_test

import (
	"context"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// GWKS-767: an ordinary store write (a settings save, as plain as the
// deployment update that failed in the extension module contract test)
// that the database leader refuses for a checkpoint is made once the
// checkpoint ends, whichever of its statements was refused.
//
// GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 GPUWORKS_DQLITE_CLIENT=upstream CGO_ENABLED=0 go test -tags dqlite,nosqlite3 -run 'TestAnOrdinaryStoreWriteWaitsOutACheckpoint' ./internal/server/cluster/
func TestAnOrdinaryStoreWriteWaitsOutACheckpoint(t *testing.T) {
	cluster.RequireDatabaseHelper(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	db, err := cluster.OpenSingleDatabase(ctx, t.TempDir(), "gpuworks.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	normal, scheduling, refusals := cluster.CheckpointRefusingPools(t, db, "gpuworks.db")
	st, err := store.OpenReplicated(ctx, normal, scheduling, bus.New(), store.ReplicatedBackend())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for i, statement := range []string{"BEGIN IMMEDIATE", "UPDATE `settings`", "COMMIT"} {
		t.Run(statement, func(t *testing.T) {
			value := []string{"one", "two", "three"}[i]
			refusals.Arm(statement, 3)
			defer refusals.Disarm()
			if err := st.SetSetting(store.SettingImageRegistryRewrites, value); err != nil {
				t.Fatalf("a settings save whose %s was refused for a checkpoint failed: %v", statement, err)
			}
			if got := refusals.Refused(); got != 3 {
				t.Fatalf("refused %d times, want 3", got)
			}
			refusals.Disarm()
			if got := st.GetSetting(store.SettingImageRegistryRewrites); got != value {
				t.Fatalf("setting = %q, want %q", got, value)
			}
		})
	}
}
