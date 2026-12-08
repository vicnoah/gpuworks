package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// A benchmark carries the dataset an import answered (BenchmarkWizard sends
// it back whole), so its create takes a body as large as the largest import
// answers: the import reads up to 5 MiB of JSONL, and a create over the
// general 1 MiB body limit is not refused as too large (GWKS-596 review B3).
func TestBenchmarkCreateTakesTheDatasetAnImportAnswers(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "benchmark_body_limit"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	signer, _ := auth.NewTokenSigner("benchmark-body-limit", time.Hour)
	token, _ := managementSessionTestToken(t, st, signer, auth.Claims{UserID: 1, Username: "admin", Role: "admin"})
	handler := Router(Deps{Outside: OutsideSources{AllowPrivateHosts: []string{"127.0.0.1"}}, Store: st, Bus: bus.New(), AuthSigner: signer})
	call := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	// The largest import: many one-word samples just under the import's
	// limit, which is the shape that grows most when answered as JSON.
	var lines []string
	size := 0
	for size < benchmarkDatasetImportLimit-128 {
		line := fmt.Sprintf(`{"messages":[{"role":"user","content":"q%d"}]}`, len(lines))
		lines = append(lines, line)
		size += len(line) + 1
	}
	imported := call("/api/v1/benchmarks/datasets/import", strings.Join(lines, "\n"))
	if imported.Code != http.StatusOK {
		t.Fatalf("import = %d %.300s", imported.Code, imported.Body)
	}
	answer := imported.Body.Bytes()
	if len(answer) <= 1<<20 {
		t.Fatalf("the import answered %d bytes, want more than the general limit to prove anything", len(answer))
	}
	for _, dataset := range []json.RawMessage{answer} {
		body := fmt.Sprintf(`{"name":"large-dataset","deployment_id":424242,"dataset":%s}`, dataset)
		rec := call("/api/v1/benchmarks", body)
		var refusal struct {
			Code   string         `json:"code"`
			Params map[string]any `json:"params"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &refusal)
		if rec.Code == http.StatusRequestEntityTooLarge || refusal.Params["field"] == "body" {
			t.Fatalf("a create of %d bytes carrying an imported dataset = %d %.300s", len(body), rec.Code, rec.Body)
		}
	}
	// Past the limit it is refused as too large, not read.
	over := fmt.Sprintf(`{"name":"too-large","dataset":{"kind":"imported","pad":"%s"}}`, strings.Repeat("x", benchmarkCreateBodyLimit))
	if rec := call("/api/v1/benchmarks", over); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a create over the limit = %d %.200s, want 413", rec.Code, rec.Body)
	}
}

// Just over the general 1 MiB limit, the create body is read.
func TestBenchmarkCreateReadsABodyJustOverTheGeneralLimit(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "benchmark_body_just_over"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &apiHandlers{d: Deps{Store: st}}
	pad := strings.Repeat("x", (1<<20)+1024)
	body := fmt.Sprintf(`{"name":"just-over","deployment_id":424242,"dataset":{"kind":"imported","samples":[{"messages":[{"role":"user","content":%q}]}]}}`, pad)
	rec := httptest.NewRecorder()
	h.createBenchmark(rec, httptest.NewRequest(http.MethodPost, "/api/v1/benchmarks", strings.NewReader(body)))
	if rec.Code == http.StatusRequestEntityTooLarge || strings.Contains(rec.Body.String(), `"field":"body"`) {
		t.Fatalf("a create of %d bytes = %d %.300s", len(body), rec.Code, rec.Body)
	}
}

// Imports, therefore creates (GWKS-596 review B3): an import answers each
// sample re-encoded as a messages document, which grows a prompt line and a
// plain-text line many times over. Every format either imports into an
// answer a create takes, or is refused at the import with its figures -
// never imported and then refused at the create.
func TestABenchmarkDatasetThatImportsAlsoCreates(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "benchmark_import_creates"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	signer, _ := auth.NewTokenSigner("benchmark-import-creates", time.Hour)
	token, _ := managementSessionTestToken(t, st, signer, auth.Claims{UserID: 1, Username: "admin", Role: "admin"})
	handler := Router(Deps{Outside: OutsideSources{AllowPrivateHosts: []string{"127.0.0.1"}}, Store: st, Bus: bus.New(), AuthSigner: signer})
	call := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	file := func(line func(int) string, size int) string {
		var b strings.Builder
		for i := 0; b.Len() < size; i++ {
			b.WriteString(line(i))
			b.WriteByte('\n')
		}
		return b.String()
	}
	formats := map[string]func(int) string{
		// Code and HTML prompts: the browser sends < > & as they are, so the
		// import counts them that way (SetEscapeHTML(false)).
		"html":       func(i int) string { return fmt.Sprintf("%s %d", strings.Repeat("<a&b>", 12), i) },
		"messages":   func(i int) string { return fmt.Sprintf(`{"messages":[{"role":"user","content":"q%d"}]}`, i) },
		"prompt":     func(i int) string { return fmt.Sprintf(`{"prompt":"p%d"}`, i) },
		"plain text": func(i int) string { return fmt.Sprintf("line %d", i) },
	}
	// Both outcomes are reached: a large plain-text file answers more than a
	// create takes and is refused at the import, a 1 MiB one creates.
	refusedAtImport := map[string]bool{"plain text 5238784": true, "plain text 1048576": false, "messages 5238784": false, "html 5238784": false}
	for name, line := range formats {
		for _, size := range []int{1 << 20, benchmarkDatasetImportLimit - 4096} {
			t.Run(fmt.Sprintf("%s %d bytes", name, size), func(t *testing.T) {
				imported := call("/api/v1/benchmarks/datasets/import", file(line, size))
				if want, pinned := refusedAtImport[fmt.Sprintf("%s %d", name, size)]; pinned && want != (imported.Code != http.StatusOK) {
					t.Fatalf("import of %d bytes of %s = %d, want refused %v", size, name, imported.Code, want)
				}
				if imported.Code != http.StatusOK {
					var refusal struct {
						Code   string         `json:"code"`
						Params map[string]any `json:"params"`
					}
					_ = json.Unmarshal(imported.Body.Bytes(), &refusal)
					if imported.Code != http.StatusBadRequest || refusal.Code != ErrorBenchmarkDatasetTooLarge ||
						refusal.Params["limit"] != float64(benchmarkDatasetAnswerLimit) || refusal.Params["bytes"].(float64) <= float64(benchmarkDatasetAnswerLimit) || refusal.Params["samples"].(float64) < 1 {
						t.Fatalf("import = %d %.300s, want 200 or 400 %s with bytes over limit", imported.Code, imported.Body, ErrorBenchmarkDatasetTooLarge)
					}
					return
				}
				body := fmt.Sprintf(`{"name":"imported-%d","deployment_id":424242,"dataset":%s}`, size, imported.Body.Bytes())
				rec := call("/api/v1/benchmarks", body)
				if rec.Code == http.StatusRequestEntityTooLarge || strings.Contains(rec.Body.String(), `"field":"body"`) {
					t.Fatalf("imported %d bytes of %s into %d, and the create of %d bytes = %d %.200s", size, name, imported.Body.Len(), len(body), rec.Code, rec.Body)
				}
			})
		}
	}
}

// What the import measures is an upper bound on what the browser sends back
// (JSON.stringify of the parsed answer): < > & are counted as written, as
// JSON.stringify writes them, while U+2028, U+2029 and invalid UTF-8 stay
// escaped as six bytes, more than the raw character the browser writes.
func TestABenchmarkDatasetAnswerCountsTheBytesTheBrowserSends(t *testing.T) {
	h := &apiHandlers{}
	rec := httptest.NewRecorder()
	h.importBenchmarkDataset(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("<b> & </b>\nline\u2028sep\nbad \xff byte\n")))
	if rec.Code != http.StatusOK {
		t.Fatalf("import = %d %s", rec.Code, rec.Body)
	}
	answer := rec.Body.String()
	for _, want := range []string{`"content":"<b> & </b>"`, `line\u2028sep`, `bad \ufffd byte`} {
		if !strings.Contains(answer, want) {
			t.Fatalf("answer lacks %s: %s", want, answer)
		}
	}
}
