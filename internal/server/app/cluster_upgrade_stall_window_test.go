//go:build linux && dqlite

package app

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// An upgrade wait reaches the storage stall window (GWKS-790): each mark that
// markClusterUpgrade(true) or waitForClusterUpgrade makes is one call to
// cluster.StorageStallsAwaitUpgrade, and ending the upgrade makes none.
func TestClusterUpgradeMarksReachTheStallWindow(t *testing.T) {
	if reflect.ValueOf(markStorageStallsAwaiting).Pointer() != reflect.ValueOf(cluster.StorageStallsAwaitUpgrade).Pointer() {
		t.Fatal("the app's stall mark is not cluster.StorageStallsAwaitUpgrade")
	}
	calls := 0
	previous := markStorageStallsAwaiting
	markStorageStallsAwaiting = func() { calls++ }
	t.Cleanup(func() { markStorageStallsAwaiting = previous })
	a := &App{log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	a.markClusterUpgrade(true)
	if calls != 1 {
		t.Fatalf("an upgrade mark reached the stall window %d times, want 1", calls)
	}
	a.markClusterUpgrade(false)
	if calls != 1 {
		t.Fatalf("ending the upgrade reached the stall window: %d calls, want still 1", calls)
	}

	// The wait marks before it waits; a cancelled context ends the wait at once
	// with no member runtime or business gate to consult.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	announced := false
	if a.waitForClusterUpgrade(ctx, &announced) {
		t.Fatal("waitForClusterUpgrade returned true with a cancelled context")
	}
	if calls != 2 {
		t.Fatalf("waiting for the upgrade reached the stall window %d times in total, want 2", calls)
	}
}
