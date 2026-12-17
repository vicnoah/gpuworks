package benchmark

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
	fakehandler "gpuworks.ai/gpuworks/test/fake-engine/handler"
)

// A run that names the engine as its tokenizer source builds its prompts from
// the target's own tokenize and detokenize and runs to the end. The target is
// a vLLM reached directly: it serves both at the root only, and answers an id
// past its vocabulary with 200 and empty text, as vLLM 0.30 and 0.34 do.
func TestServerBenchmarkWithTheEngineTokenizerRunsAgainstVLLM(t *testing.T) {
	var asked sync.Map
	fake := fakehandler.New(fakehandler.Options{Model: "fake-model", Vocabulary: 4000, PromptTokens: 4, CompletionTokens: 2, ResponseText: "xy"})
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(r.URL.Path, true)
		fake.ServeHTTP(w, r)
	}))
	defer engine.Close()
	env := testenv.NewWithPrivateHTTPHosts(t, "127.0.0.1")
	body, _ := json.Marshal(map[string]any{
		"name": "engine tokenizer", "target_kind": "external", "base_url": engine.URL, "model": "fake-model", "load_origin": "server",
		"tokenizer_source": "engine", "dataset": map[string]any{"kind": "random", "input_tokens": 8, "output_tokens": 2}, "mode": "grid",
		"search": map[string]any{"concurrency": []int{1}, "isl": []int{8}, "osl": []int{2}, "requests_per_point_multiplier": 2},
	})
	resp, err := env.API(t).PostJSON("/api/v1/benchmarks", body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("create status=%d", resp.StatusCode)
	}
	var created struct {
		ID uint `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	var run *store.BenchmarkRun
	env.Eventually(t, 30*time.Second, func() bool {
		run, _ = env.Store().GetBenchmarkRun(created.ID)
		return run != nil && (run.State == "done" || run.State == "failed" || run.State == "canceled")
	})
	if run.State != "done" || strings.Contains(run.Warnings, proto.BenchmarkWarningTokenizerLoad) {
		t.Fatalf("run state=%s error=%q warnings=%s", run.State, run.Error, run.Warnings)
	}
	if run.TokenizerRef != "engine:" {
		t.Fatalf("tokenizer_ref = %q, want the engine with no fallback", run.TokenizerRef)
	}
	for _, path := range []string{"/tokenize", "/detokenize"} {
		if _, ok := asked.Load(path); !ok {
			t.Fatalf("the engine's %s was not asked", path)
		}
	}
	points, err := env.Store().InTenant(store.DefaultTenantID).ListBenchmarkPoints(created.ID)
	if err != nil || len(points) != 1 {
		t.Fatalf("points=%+v err=%v", points, err)
	}
}
