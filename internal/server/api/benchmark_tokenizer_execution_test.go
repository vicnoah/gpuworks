package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/benchexec"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
	"gpuworks.ai/gpuworks/internal/testenv/testport"
)

func benchmarkTestTokenizer(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tokenizer.json")
	if err := os.WriteFile(path, []byte(`{"model":{"vocab":{"a":0,"b":1}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// benchmarkArtifactDir is a server's benchmark artifact directory as the
// server lays it out, <data dir>/benchmark-artifacts: a managed tokenizer is
// a file directly in a directory of that name.
func benchmarkArtifactDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "benchmark-artifacts")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	return dir
}

// benchmarkArtifactTokenizer is a tokenizer in a server's benchmark artifact
// directory under the name upload gives it: the only file a server-origin
// create accepts.
func benchmarkArtifactTokenizer(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "tokenizer-test.json")
	if err := os.WriteFile(path, []byte(`{"model":{"vocab":{"a":0,"b":1}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestServerBenchmarkPersistsTokenizerFailureWithoutMeasurements(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n"))
	}))
	t.Cleanup(fixture.Close)
	st, err := store.Open(memdb.DSN(t, "benchmark_tokenizer_warning"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	run, err := st.InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{
		Name: "tokenizer warning", BaseURL: fixture.URL, Model: "m", LoadOrigin: "server",
		Dataset: `{"kind":"random","input_tokens":2,"output_tokens":1}`,
		Mode:    "grid", Search: `{"concurrency":[1],"isl":[2],"osl":[1],"requests_per_point_multiplier":1}`,
		TokenizerRef: filepath.Join(t.TempDir(), "missing-tokenizer.json"),
	}, store.BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	h := &apiHandlers{d: Deps{Outside: OutsideSources{AllowPrivateHosts: []string{"127.0.0.1"}}, Store: st}}
	h.runServerBenchmark(context.Background(), run)
	persisted, err := st.GetBenchmarkRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.State != "failed" || !strings.Contains(persisted.Error, "tokenizer") || !strings.Contains(persisted.Verdict, `"kind":"failed"`) || !strings.Contains(persisted.Warnings, proto.BenchmarkWarningTokenizerLoad) {
		t.Fatalf("run after tokenizer failure = %+v", persisted)
	}
	points, err := st.InTenant(store.DefaultTenantID).ListBenchmarkPoints(run.ID)
	if err != nil || len(points) != 0 {
		t.Fatalf("server-origin curve points=%+v err=%v", points, err)
	}
}

func TestTokenizerTransportFailurePersistsOnlySafeDiagnostic(t *testing.T) {
	// An address nothing listens on. A closed httptest server's port comes
	// from the kernel's ephemeral range, where another test's listener can
	// take it before the download dials it; testport's pool lies below that
	// range, and the port is never bound here.
	endpoint := testport.Address(t)
	ref := "http://tokenizer-user:tokenizer-password@" + endpoint + "/tokenizer.json?access_token=tokenizer-query-secret"
	st, err := store.Open(memdb.DSN(t, "benchmark_tokenizer_safe_error"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	run, err := st.InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{Name: "safe tokenizer failure", Model: "m", LoadOrigin: "server", TokenizerRef: ref, Dataset: `{"kind":"random"}`, Search: `{}`, Mode: "sla"}, store.BenchmarkConflictStart)
	if err != nil {
		t.Fatal(err)
	}
	handlers := &apiHandlers{d: Deps{Store: st}}
	handlers.runServerBenchmark(context.Background(), run)
	persisted, err := st.GetBenchmarkRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	signer, _ := auth.NewTokenSigner("tokenizer-safe-error", time.Hour)
	token, _ := managementSessionTestToken(t, st, signer, auth.Claims{UserID: 1, Username: "admin", Role: "admin"})
	router := Router(Deps{Store: st, Bus: bus.New(), AuthSigner: signer})
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/benchmarks/%d", run.ID), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("detail status=%d", response.Code)
	}
	var detail struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{persisted.Error, detail.Error} {
		for _, secret := range []string{"tokenizer-user", "tokenizer-password", "tokenizer-query-secret", "access_token"} {
			if strings.Contains(text, secret) {
				t.Fatal("tokenizer diagnostic exposed credentials")
			}
		}
		if !strings.Contains(text, "connection refused") {
			t.Fatalf("missing useful safe cause: %q", text)
		}
	}
	if persisted.State != "failed" || !strings.Contains(persisted.Verdict, `"kind":"failed"`) {
		t.Fatalf("state=%q verdict=%q", persisted.State, persisted.Verdict)
	}
}

// GWKS-796, ADR 0120 decisions 2.3 and 2.4 at execution: a server run whose
// tokenizer another member took fetches it before the first request, keeps
// the reference it was created with, and measures in exact mode; an older
// run naming another member's absolute upload path resolves by name here.
func TestServerBenchmarkResolvesAndFetchesAnArtifactTokenizer(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n"))
	}))
	t.Cleanup(fixture.Close)
	st, err := store.Open(memdb.DSN(t, "benchmark_tokenizer_artifact_fetch"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	body := []byte(`{"model":{"vocab":{"a":0,"b":1}}}`)
	name := benchexec.TokenizerName(body, ".json")
	dir := benchmarkArtifactDir(t)
	fetched := 0
	h := &apiHandlers{d: Deps{Outside: OutsideSources{AllowPrivateHosts: []string{"127.0.0.1"}}, Store: st, Benchmarks: BenchmarkHooks{ArtifactDir: dir, Tokenizers: benchexec.TokenizerFiles{
		Fetch: func(_ context.Context, asked string) ([]byte, error) {
			fetched++
			if asked != name {
				return nil, fmt.Errorf("asked for %q", asked)
			}
			return body, nil
		},
	}}}}
	for _, ref := range []string{"artifact://" + name, "/var/lib/another-member/benchmark-artifacts/" + name} {
		t.Run(ref, func(t *testing.T) {
			run, err := st.InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{
				Name: "artifact tokenizer", BaseURL: fixture.URL, Model: "m", LoadOrigin: "server",
				Dataset: `{"kind":"random","input_tokens":2,"output_tokens":1}`,
				Mode:    "grid", Search: `{"concurrency":[1],"isl":[2],"osl":[1],"requests_per_point_multiplier":1}`,
				TokenizerRef: ref,
			}, store.BenchmarkConflictStart)
			if err != nil {
				t.Fatal(err)
			}
			h.runServerBenchmark(context.Background(), run)
			persisted, err := st.GetBenchmarkRun(run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if persisted.State != "done" || strings.Contains(persisted.Warnings, proto.BenchmarkWarningTokenizerLoad) {
				t.Fatalf("run = state %q error %q warnings %q, want done without a tokenizer warning", persisted.State, persisted.Error, persisted.Warnings)
			}
			if persisted.TokenizerRef != ref {
				t.Fatalf("stored tokenizer_ref = %q, want it unchanged %q", persisted.TokenizerRef, ref)
			}
		})
	}
	if fetched != 1 {
		t.Fatalf("fetches = %d, want one: the first run stores the file, the second finds it", fetched)
	}
	if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != string(body) {
		t.Fatalf("fetched copy = %q, %v", got, err)
	}
}
