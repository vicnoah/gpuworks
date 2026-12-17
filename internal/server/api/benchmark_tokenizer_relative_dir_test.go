package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/benchexec"
)

// A server started with a relative data directory (the default "./data", and
// `serve --data ./data` in the getting-started guide) has a relative artifact
// directory. Upload and node fetch answer artifact://<content name>, the
// same on every member (ADR 0120 decision 2.1), the file lands directly in
// that directory, and the default console flow, an uploaded or automatically
// fetched tokenizer measured from the server, passes the create check.
func TestBenchmarkTokenizerFromARelativeArtifactDirectoryIsAccepted(t *testing.T) {
	f := newTokenizerFixture(t, "benchmark_tokenizer_relative_dir")
	a := f.admission
	a.handlers.d.Server = StaticServerSettings{Loopback: "http://127.0.0.1:1"}
	t.Chdir(t.TempDir())
	a.handlers.d.Benchmarks.ArtifactDir = filepath.Join("data", "benchmark-artifacts")
	wantDir, err := filepath.Abs(a.handlers.d.Benchmarks.ArtifactDir)
	if err != nil {
		t.Fatal(err)
	}

	body := `{"model":{"vocab":{"a":0}}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/benchmarks/tokenizers/import", strings.NewReader(body))
	rec := httptest.NewRecorder()
	a.handlers.importBenchmarkTokenizer(rec, req)
	var imported struct {
		TokenizerRef string `json:"tokenizer_ref"`
		Name         string `json:"name"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &imported) != nil {
		t.Fatalf("import status=%d body=%s", rec.Code, rec.Body.String())
	}
	if want := benchexec.TokenizerName([]byte(body), ".json"); imported.Name != want || imported.TokenizerRef != "artifact://"+want {
		t.Fatalf("uploaded = %+v, want artifact://%s", imported, want)
	}
	if got, err := os.ReadFile(filepath.Join(wantDir, imported.Name)); err != nil || string(got) != body {
		t.Fatalf("uploaded file in %q = %q, %v", wantDir, got, err)
	}

	f.placeTokenizer(t, t.TempDir())
	fetched := f.resolve(t, f.autoRequest("server"))
	name, ok := strings.CutPrefix(fetched, "artifact://")
	if !ok {
		t.Fatalf("fetched tokenizer = %q, want an artifact:// reference", fetched)
	}
	if _, err := os.Stat(filepath.Join(wantDir, name)); err != nil {
		t.Fatal(err)
	}

	dep, _ := a.managedTarget(t, "relative-data-directory")
	for name, reference := range map[string]string{
		"uploaded":                   imported.TokenizerRef,
		"fetched behind the engine":  "engine:" + fetched,
		"uploaded behind the engine": "engine:" + imported.TokenizerRef,
	} {
		t.Run(name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"name": "relative data directory", "target_kind": "instance", "deployment_id": dep.ID, "load_origin": "server", "tokenizer_ref": reference, "allow_conflict": true})
			if rec := a.create(t, string(body)); rec.Code != http.StatusAccepted {
				t.Fatalf("create status=%d body=%s, want 202", rec.Code, rec.Body.String())
			}
		})
	}
}
