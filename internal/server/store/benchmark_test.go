package store

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func TestBenchmarkRunAndStatusPersistence(t *testing.T) {
	st, err := Open(memdb.DSN(t, "benchmark_store_test"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	run, err := st.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{Name: "smoke", LoadOrigin: "server", BaseURL: "http://fixture", Dataset: `{"kind":"random"}`}, BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	if run.NumGPUs != 0 {
		t.Fatalf("default num_gpus=%d, want 0 (unknown)", run.NumGPUs)
	}
	result, _ := json.Marshal(map[string]any{"output_tput": 12.5})
	point, _ := json.Marshal(BenchmarkPoint{Seq: 1, Concurrency: 2, State: "done", OutputTput: 12.5})
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "done", Result: result, Point: point}); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetBenchmarkRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "done" {
		t.Fatalf("state=%q", got.State)
	}
	points, err := st.InTenant(DefaultTenantID).ListBenchmarkPoints(run.ID)
	if err != nil || len(points) != 1 || points[0].OutputTput != 12.5 {
		t.Fatalf("points=%+v err=%v", points, err)
	}
}

func TestBenchmarkPointWirePersistsPeaksAndTiming(t *testing.T) {
	st, err := Open(memdb.DSN(t, "benchmark_point_wire"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	run, _ := st.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{LoadOrigin: "server"}, BenchmarkConflictStart)
	started := time.Date(2026, 8, 25, 1, 2, 3, 0, time.UTC)
	ended := started.Add(12 * time.Second)
	point, _ := json.Marshal(map[string]any{
		"seq": 1, "state": "done", "max_output_tput": 42.5, "max_total_tput": 84.5, "request_rate": 2.5, "concurrency": 16,
		"started_at": started, "ended_at": ended,
	})
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "running", Point: point}); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetBenchmarkPoint(run.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.MaxOutputTput != 42.5 || got.MaxTotalTput != 84.5 || got.RequestRate != 2.5 || got.Concurrency != 16 || got.StartedAt == nil || !got.StartedAt.Equal(started) || got.EndedAt == nil || !got.EndedAt.Equal(ended) {
		t.Fatalf("persisted point = %+v", got)
	}
}

func TestBenchmarkStatusRejectsWrongAgent(t *testing.T) {
	st, err := Open(memdb.DSN(t, "benchmark_status_node_test"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	n, _, err := st.CreateNodePending("node", "agent_dial")
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{Name: "smoke", LoadOrigin: "other-node"}, BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyBenchmarkStatus(n.ID, proto.BenchmarkStatus{ID: run.ID, State: "running"}); err == nil {
		t.Fatal("expected node mismatch")
	}
}

func TestBenchmarkStatusDoesNotRegress(t *testing.T) {
	st, err := Open(memdb.DSN(t, "benchmark_status_transition_test"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	run, err := st.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{Name: "transition", LoadOrigin: "server"}, BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "pending"}); err == nil {
		t.Fatal("expected running -> pending rejection")
	}
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "failed"}); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetBenchmarkRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "done" {
		t.Fatalf("terminal state regressed: %q", got.State)
	}
}

func TestBenchmarkProgressPersistsCurrentPointAndTrueRequestTotal(t *testing.T) {
	st, err := Open(memdb.DSN(t, "benchmark_progress_point"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	run, _ := st.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{LoadOrigin: "server"}, BenchmarkConflictStart)
	current := &proto.BenchmarkCurrentPoint{Seq: 3, Concurrency: 4, TargetISL: 4096, TargetOSL: 1024, RequestTotal: 40}
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "running", PointIndex: 3, Completed: 32, CurrentPoint: current}); err != nil {
		t.Fatal(err)
	}
	run, _ = st.GetBenchmarkRun(run.ID)
	var progress proto.BenchmarkStatus
	if err := json.Unmarshal([]byte(run.Progress), &progress); err != nil {
		t.Fatal(err)
	}
	if progress.CurrentPoint == nil || *progress.CurrentPoint != *current || progress.Completed != 32 {
		t.Fatalf("progress = %+v", progress)
	}
}

func TestDeleteBenchmarkRunCascadesPointsAndRejectsActive(t *testing.T) {
	st, err := Open(memdb.DSN(t, "benchmark_delete"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	active, _ := st.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{LoadOrigin: "server", State: "running"}, BenchmarkConflictStart)
	if err := st.InTenant(DefaultTenantID).DeleteBenchmarkRun(active.ID); !errors.Is(err, ErrBenchmarkActive) {
		t.Fatalf("active delete err=%v", err)
	}
	done, _ := st.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{LoadOrigin: "server", State: "done"}, BenchmarkConflictStart)
	_ = st.InTenant(DefaultTenantID).UpsertBenchmarkPoint(&BenchmarkPoint{RunID: done.ID, Seq: 1})
	if err := st.InTenant(DefaultTenantID).DeleteBenchmarkRun(done.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetBenchmarkRun(done.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("run lookup err=%v", err)
	}
	points, _ := st.InTenant(DefaultTenantID).ListBenchmarkPoints(done.ID)
	if len(points) != 0 {
		t.Fatalf("orphan points=%+v", points)
	}
}

func TestCanceledBenchmarkRetainsWarmupDiagnosticWithoutReopening(t *testing.T) {
	st, err := Open(memdb.DSN(t, "benchmark_warmup_cancel"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	run, err := st.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{Name: "warmup", LoadOrigin: "server"}, BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "running", CurrentPoint: &proto.BenchmarkCurrentPoint{Warmup: true}}); err != nil {
		t.Fatal(err)
	}
	if err := st.InTenant(DefaultTenantID).CancelBenchmarkRun(run.ID, "user canceled"); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`[{"version":1,"point_seq":0,"session_id":"warmup-1","attempt":1,"http_status":503,"error_text":"engine restarting"}]`)
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "running", Warmup: raw, Message: "must not replace cancellation"}); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetBenchmarkRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var progress proto.BenchmarkStatus
	if json.Unmarshal([]byte(got.Progress), &progress) != nil || string(progress.Warmup) != string(raw) || got.State != "canceled" || got.Error != "user canceled" {
		t.Fatalf("cancellation metadata=%+v progress=%s", got, got.Progress)
	}
	points, err := st.InTenant(DefaultTenantID).ListBenchmarkPoints(run.ID)
	if err != nil || len(points) != 0 {
		t.Fatalf("warmup became measured point: %+v %v", points, err)
	}
}

func TestBenchmarkWarmupEvidenceSurvivesMeasuredProgress(t *testing.T) {
	st, err := Open(memdb.DSN(t, "benchmark_warmup_progress"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	run, err := st.InTenant(DefaultTenantID).CreateBenchmarkRun(&BenchmarkRun{Name: "recovered", LoadOrigin: "server"}, BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`[{"version":1,"point_seq":0,"session_id":"warmup-1","attempt":1,"http_status":503,"error_text":"engine restarting"},{"version":1,"point_seq":0,"session_id":"warmup-1","attempt":2,"http_status":200}]`)
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "running", Warmup: raw, CurrentPoint: &proto.BenchmarkCurrentPoint{Warmup: true}}); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyBenchmarkStatus(0, proto.BenchmarkStatus{ID: run.ID, State: "running", PointIndex: 1, CurrentPoint: &proto.BenchmarkCurrentPoint{Seq: 1}}); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetBenchmarkRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var progress proto.BenchmarkStatus
	if json.Unmarshal([]byte(got.Progress), &progress) != nil || string(progress.Warmup) != string(raw) || progress.CurrentPoint == nil || progress.CurrentPoint.Warmup {
		t.Fatalf("measured progress lost recovery evidence: %s", got.Progress)
	}
}

func TestCanceledWarmupEvidenceRejectsDelayedShorterHistory(t *testing.T) {
	previous := json.RawMessage(`[{"attempt":1},{"attempt":2}]`)
	for _, incoming := range []json.RawMessage{nil, json.RawMessage(`[{"attempt":1}]`), json.RawMessage(`{"unexpected":"object"}`)} {
		if got := retainBenchmarkWarmup(previous, incoming); string(got) != string(previous) {
			t.Fatalf("delayed history discarded attempts: %s", got)
		}
	}
}
