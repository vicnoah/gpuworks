package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A server started with a relative data directory (the default "./data", and
// `serve --data ./data` in the getting-started guide) has a relative artifact
// directory. Upload and node fetch must still answer an absolute path, so the
// default console flow, an uploaded or automatically fetched tokenizer
// measured from the server, passes the create check (ADR 0095, addendum of
// 2026-12-05, decision 11).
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

	req := httptest.NewRequest(http.MethodPost, "/api/v1/benchmarks/tokenizers/import", strings.NewReader(`{"model":{"vocab":{"a":0}}}`))
	rec := httptest.NewRecorder()
	a.handlers.importBenchmarkTokenizer(rec, req)
	var imported struct {
		TokenizerRef string `json:"tokenizer_ref"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &imported) != nil {
		t.Fatalf("import status=%d body=%s", rec.Code, rec.Body.String())
	}
	if filepath.Dir(imported.TokenizerRef) != wantDir {
		t.Fatalf("uploaded tokenizer_ref = %q, want a file directly in %q", imported.TokenizerRef, wantDir)
	}

	remote := f.placeTokenizer(t, t.TempDir())
	fetched := f.resolve(t, f.autoRequest("server"))
	if fetched == remote || filepath.Dir(fetched) != wantDir {
		t.Fatalf("fetched tokenizer = %q, want a copy directly in %q", fetched, wantDir)
	}
	if _, err := os.Stat(fetched); err != nil {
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
