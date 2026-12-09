package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/benchexec"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The executor New builds checks a queued gateway run's stored credential
// with the gateway's own authentication (ADR 0124, 2026-12-04 amendment): a
// credential the gateway would refuse ends the run at admission, before it
// is ever claimed, instead of letting every request it sends be refused.
func TestTheLeaderTermFailsAGatewayRunWhoseCredentialLapsed(t *testing.T) {
	dir := t.TempDir()
	a, err := New(Config{Addr: "127.0.0.1:0", DataDir: dir, DBPath: filepath.Join(dir, "gpuworks.db"), AdminUser: "admin", AdminPassword: "benchmark-credential-password"}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.proxy.Close(); _ = a.Store().Close() })
	st := a.Store()
	node, err := st.RegisterNode("n1", store.HashToken("n1"), "n1")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{Name: "d", ServedName: "d-served", State: store.DeployActive, Image: "engine:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "leader", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning, APIPort: 31000, GPUIndexes: `[0]`, Image: "engine:1"}); err != nil {
		t.Fatal(err)
	}
	// A stored session token the gateway refuses: its signature is not
	// this server's.
	lapsed := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1aWQiOjEsInNpZCI6ImdvbmUiLCJleHAiOjF9.c2lnbmF0dXJl"
	run, err := st.InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{Name: "queued", TargetKind: "instance", DeploymentID: dep.ID, InstanceUUID: "leader", LoadOrigin: "server", APIKey: lapsed, State: "queued", DetailCapMB: 1}, store.BenchmarkConflictQueue)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.benchmarks.RunTerm(ctx) }()
	defer func() { cancel(); <-done }()

	deadline := time.Now().Add(10 * time.Second)
	for {
		got, err := st.GetBenchmarkRun(run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != "queued" {
			var progress proto.BenchmarkStatus
			_ = json.Unmarshal([]byte(got.Progress), &progress)
			if got.State != "failed" || got.Error != store.BenchmarkErrorCredentialExpired || progress.Params["reason"] != benchexec.CredentialTokenInvalid || got.StartedAt != nil {
				t.Fatalf("run after admission: state %q error %q params %v started %v", got.State, got.Error, progress.Params, got.StartedAt)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the leader term never decided the queued gateway run")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
