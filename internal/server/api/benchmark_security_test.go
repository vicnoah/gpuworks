package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func TestExternalBenchmarkHTTPPrivateTargetPolicy(t *testing.T) {
	var hits atomic.Int32
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"fixture-model"}]}`))
	}))
	defer fixture.Close()
	for _, allowed := range []bool{false, true} {
		h := &apiHandlers{}
		if allowed {
			h.d.Outside.AllowPrivateHosts = []string{"127.0.0.1"}
		}
		before := hits.Load()
		err := h.probeExternalBenchmark(context.Background(), "server", fixture.URL, "")
		if allowed && err != nil {
			t.Fatalf("explicit fixture exception: %v", err)
		}
		if !allowed && (err == nil || hits.Load() != before) {
			t.Fatalf("default probe reached private endpoint: error=%v hits=%d", err, hits.Load()-before)
		}
		body, _ := json.Marshal(map[string]string{"url": fixture.URL, "node_uuid": "server"})
		rec := httptest.NewRecorder()
		h.listBenchmarkModels(rec, httptest.NewRequest(http.MethodPost, "/api/v1/benchmarks/models", strings.NewReader(string(body))))
		if allowed && (rec.Code != 200 || !strings.Contains(rec.Body.String(), "fixture-model")) {
			t.Fatalf("explicit exception models=%d %s", rec.Code, rec.Body.String())
		}
		if !allowed && (rec.Code != http.StatusConflict || hits.Load() != before || strings.Contains(rec.Body.String(), "dial tcp")) {
			t.Fatalf("default models=%d %s hits=%d", rec.Code, rec.Body.String(), hits.Load()-before)
		}
	}
}

func TestServerExternalBenchmarkExecutionUsesHTTPPolicy(t *testing.T) {
	var requests atomic.Int32
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n"))
	}))
	defer fixture.Close()
	for _, allowed := range []bool{false, true} {
		st := urlModelStore(t, fmt.Sprintf("benchmark_http_execution_%v", allowed))
		run, err := st.InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{TokenizerRef: benchmarkTestTokenizer(t), Name: "policy", TargetKind: "external", BaseURL: fixture.URL, Model: "m", LoadOrigin: "server", Dataset: `{"kind":"random","input_tokens":2,"output_tokens":1}`, Mode: "grid", Search: `{"concurrency":[1],"isl":[2],"osl":[1],"requests_per_point_multiplier":1}`}, store.BenchmarkConflictStart)
		if err != nil {
			t.Fatal(err)
		}
		h := &apiHandlers{d: Deps{Store: st}}
		if allowed {
			h.d.Outside.AllowPrivateHosts = []string{"127.0.0.1"}
		}
		before := requests.Load()
		h.runServerBenchmark(context.Background(), run)
		if allowed && requests.Load() <= before {
			t.Fatal("explicit private fixture was not measured")
		}
		if !allowed && requests.Load() != before {
			t.Fatal("server-origin run bypassed private target policy")
		}
	}
}

func TestBenchmarkNameRejectedBeforeProbe(t *testing.T) {
	h := &apiHandlers{}
	raw, _ := json.Marshal(map[string]string{"name": strings.Repeat("A", deployment.MaxNameRunes+1)})
	rec := httptest.NewRecorder()
	h.createBenchmark(rec, httptest.NewRequest(http.MethodPost, "/api/v1/benchmarks", strings.NewReader(string(raw))))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"field":"name"`) {
		t.Fatalf("name rejection=%d %s", rec.Code, rec.Body.String())
	}
}
