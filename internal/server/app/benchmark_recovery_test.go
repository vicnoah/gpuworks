package app

import (
	"log/slog"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// Starting a member changes no benchmark run: a follower restarting must not
// fail a run the leader is executing, and what an ended term left behind is
// the next term's to handle (ADR 0124 decision 8).
func TestNewLeavesBenchmarkRunsToTheLeaderTerm(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		Addr:          "127.0.0.1:0",
		DataDir:       dir,
		DBPath:        filepath.Join(dir, "gpuworks.db"),
		AdminUser:     "admin",
		AdminPassword: "benchmark-recovery-password",
	}
	first, err := New(cfg, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	// New starts the proxy's route-table goroutine outside of Run; this test
	// never calls Run, so close it explicitly (ordered before the store close
	// three lines down) rather than leak it ticking against a closed db for
	// the rest of the test binary.
	defer first.proxy.Close()
	serverRun, err := first.Store().InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{LoadOrigin: "server", State: "running"}, store.BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	pendingRun, err := first.Store().InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{LoadOrigin: "server", State: "pending"}, store.BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	agentRun, err := first.Store().InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{LoadOrigin: "node-1", State: "running"}, store.BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Store().InTenant(store.DefaultTenantID).UpsertBenchmarkPoint(&store.BenchmarkPoint{RunID: serverRun.ID, Seq: 1, OutputTput: 42}); err != nil {
		t.Fatal(err)
	}
	if err := first.Store().Close(); err != nil {
		t.Fatal(err)
	}

	second, err := New(cfg, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { second.proxy.Close(); _ = second.Store().Close() })
	for _, want := range []*store.BenchmarkRun{serverRun, pendingRun, agentRun} {
		got, err := second.Store().GetBenchmarkRun(want.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != want.State || got.Error != "" || got.EndedAt != nil {
			t.Fatalf("run %d (%s) after New: %q error %q ended %v, want it untouched", want.ID, want.LoadOrigin, got.State, got.Error, got.EndedAt)
		}
	}
	if points, _ := second.Store().InTenant(store.DefaultTenantID).ListBenchmarkPoints(serverRun.ID); len(points) != 1 {
		t.Fatalf("points %+v", points)
	}
}
