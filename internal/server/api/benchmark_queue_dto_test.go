package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// A run's place in the queue, its admission, what it allows and whether it
// has ended reach the wire as the server derives them (ADR 0124 decision 9):
// a queued run has queue{position, blockers, expires_at} and an unknown
// wait; an admitted one has admitted_at and the wait it observed, 0 when it
// never queued; a run from before admission was recorded has a null wait,
// not 0. Only a finished run reads as ended.
func TestBenchmarkQueueDTOWire(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "benchmark_queue_dto"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	run := func(name, state string, policy store.BenchmarkConflictPolicy) *store.BenchmarkRun {
		t.Helper()
		created, err := st.InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{Name: name, TargetKind: "external", BaseURL: "http://endpoint", Model: "m", LoadOrigin: "server", State: state}, policy)
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	legacy := run("legacy", "done", store.BenchmarkConflictStart)
	holder := run("holder", "", store.BenchmarkConflictRefuse)
	queued := run("waiting", "", store.BenchmarkConflictQueue)
	if holder.State != "pending" || queued.State != "queued" {
		t.Fatalf("holder %q queued %q", holder.State, queued.State)
	}
	if err := st.SetBenchmarkQueuePolicy(store.BenchmarkQueuePolicy{MaxWaitSeconds: 3600}); err != nil {
		t.Fatal(err)
	}

	signer, _ := auth.NewTokenSigner("benchmark-queue-dto", time.Hour)
	token, _ := managementSessionTestToken(t, st, signer, auth.Claims{UserID: 1, Username: "admin", Role: "admin"})
	h := Router(Deps{Store: st, Bus: bus.New(), AuthSigner: signer})
	get := func(path string) []byte {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	var list struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(get("/api/v1/benchmarks"), &list); err != nil {
		t.Fatal(err)
	}
	byName := map[string]map[string]json.RawMessage{}
	for _, item := range list.Items {
		var name string
		_ = json.Unmarshal(item["name"], &name)
		byName[name] = item
	}
	expires := queued.CreatedAt.UTC().Add(time.Hour).Format(time.RFC3339Nano)
	for name, want := range map[string]map[string]string{
		"waiting": {
			"state":         `"queued"`,
			"queue":         fmt.Sprintf(`{"position":1,"blockers":[{"run_id":%d,"run_name":"holder","kind":"load_origin"}],"expires_at":%q}`, holder.ID, expires),
			"admitted_at":   "",
			"queue_wait_ms": "null",
			"can_cancel":    "true",
			"can_delete":    "false",
			"ended":         "false",
		},
		"holder": {
			"state":         `"pending"`,
			"queue":         "",
			"queue_wait_ms": "0",
			"can_cancel":    "true",
			"can_delete":    "false",
			"ended":         "false",
		},
		"legacy": {
			"state":         `"done"`,
			"queue":         "",
			"admitted_at":   "",
			"queue_wait_ms": "null",
			"can_cancel":    "false",
			"can_delete":    "true",
			"ended":         "true",
		},
	} {
		item, ok := byName[name]
		if !ok {
			t.Fatalf("run %q missing from the list", name)
		}
		for key, value := range want {
			if got := string(item[key]); got != value {
				t.Errorf("%s.%s = %s, want %s", name, key, got, value)
			}
		}
	}
	if raw := string(byName["holder"]["admitted_at"]); raw == "" || raw == "null" {
		t.Errorf("holder.admitted_at = %s, want the admission time", raw)
	}
	_ = legacy

	// The single read says the same as the list.
	var one map[string]json.RawMessage
	if err := json.Unmarshal(get(fmt.Sprintf("/api/v1/benchmarks/%d", queued.ID)), &one); err != nil {
		t.Fatal(err)
	}
	if string(one["queue"]) != string(byName["waiting"]["queue"]) {
		t.Fatalf("detail queue %s, list queue %s", one["queue"], byName["waiting"]["queue"])
	}
}
