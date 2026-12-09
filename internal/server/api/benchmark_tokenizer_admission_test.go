package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func TestCreateBenchmarkRejectsEmptyExplicitTokenizerReference(t *testing.T) {
	a := newBenchmarkAdmission(t, "benchmark_empty_explicit_tokenizer")
	dep, node := a.managedTarget(t, "tokenizer-admission")
	// Node-origin creation uses the real bench.probe wire response, without
	// executing a run or reaching any public model/tokenizer repository.
	a.handlers.d.CallNode = func(_ context.Context, uuid, method string, params any) (json.RawMessage, error) {
		input, ok := params.(map[string]string)
		if uuid != node.UUID || method != proto.RPCBenchProbe || !ok || input["url"] != "https://model.example" {
			return nil, fmt.Errorf("unexpected node probe %s %s", uuid, method)
		}
		return json.RawMessage(`{"data":[{"id":"m"}]}`), nil
	}
	for _, target := range []string{"instance", "external"} {
		for _, kind := range []string{"defaults", "random", "multiturn", "agentic"} {
			for _, source := range []string{"huggingface", "modelscope", "upload"} {
				for _, reference := range []string{"omitted", "", " \t\n "} {
					t.Run(fmt.Sprintf("%s/%s/%s/%q", target, kind, source, reference), func(t *testing.T) {
						body := map[string]any{"name": "invalid tokenizer", "target_kind": target, "deployment_id": dep.ID, "base_url": "https://model.example", "model": "m", "load_origin": node.UUID, "tokenizer_source": source, "allow_conflict": true}
						if kind != "defaults" {
							body["dataset"] = map[string]any{"kind": kind}
						}
						if reference != "omitted" {
							body["tokenizer_ref"] = reference
						}
						before, err := a.store.InTenant(store.DefaultTenantID).ListBenchmarkRuns()
						if err != nil {
							t.Fatal(err)
						}
						raw, _ := json.Marshal(body)
						rec := a.create(t, string(raw))
						var wire struct {
							Code   string `json:"code"`
							Params struct {
								Field string `json:"field"`
							} `json:"params"`
						}
						if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
							t.Fatal(err)
						}
						if rec.Code != http.StatusBadRequest || wire.Code != ErrorBenchmarkParameterInvalid || wire.Params.Field != "tokenizer_ref" {
							t.Errorf("missing tokenizer admitted or wrong error: status=%d body=%s", rec.Code, rec.Body.String())
						}
						after, err := a.store.InTenant(store.DefaultTenantID).ListBenchmarkRuns()
						if err != nil {
							t.Fatal(err)
						}
						if len(after) != len(before) {
							t.Errorf("invalid request persisted %d new runs", len(after)-len(before))
						}
					})
				}
			}
		}
	}
}

func TestCreateBenchmarkExplicitTokenizerReferencesArePreserved(t *testing.T) {
	a := newBenchmarkAdmission(t, "benchmark_explicit_tokenizer_preserved")
	dep, node := a.managedTarget(t, "explicit-tokenizer")
	for _, tc := range []struct{ source, reference string }{
		{"huggingface", "hf://org/selected-model"},
		{"modelscope", "ms://org/selected-model"},
		{"upload", "/var/lib/gpuworks/tokenizer-selected.json"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			body := fmt.Sprintf(`{"name":"explicit tokenizer","target_kind":"instance","deployment_id":%d,"load_origin":%q,"tokenizer_source":%q,"tokenizer_ref":%q,"allow_conflict":true}`, dep.ID, node.UUID, tc.source, " \t"+tc.reference+"\n ")
			rec := a.create(t, body)
			var created benchmarkDTO
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
				t.Fatal(err)
			}
			persisted, err := a.store.GetBenchmarkRun(created.ID)
			if err != nil {
				t.Fatal(err)
			}
			if created.TokenizerRef != tc.reference || persisted.TokenizerRef != tc.reference {
				t.Fatalf("selected reference changed: wire=%q persisted=%q", created.TokenizerRef, persisted.TokenizerRef)
			}
		})
	}
}

// A server-origin run reads its tokenizer on the server, so the only file it
// may name is one upload or fetch put in the benchmark artifact directory.
// Any other server path was refused nowhere before GWKS-782: the row reached
// the replicated database, and every cluster member's material proof failed
// on it. A node-origin run reads the node's own disk, so an absolute node path
// stays valid there, and is never server material whatever its shape; a
// relative or unclean path is valid nowhere, since a reader that cleans it
// would see another row than the one stored.
func TestCreateBenchmarkRefusesATokenizerFileTheRunCannotRead(t *testing.T) {
	a := newBenchmarkAdmission(t, "benchmark_unmanaged_tokenizer")
	// A server-origin run against a managed instance goes through the
	// server's own gateway; any loopback lets the create get that far.
	a.handlers.d.Server = StaticServerSettings{Loopback: "http://127.0.0.1:1"}
	dep, node := a.managedTarget(t, "unmanaged-tokenizer")
	outside := benchmarkTestTokenizer(t)
	dir := a.handlers.d.Benchmarks.ArtifactDir
	managed := filepath.Join(dir, "tokenizer-123.json")
	if err := os.WriteFile(managed, []byte(`{"model":{"vocab":{"a":0}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(dir, "tokenizer-linked.json")
	if err := os.Symlink(outside, linked); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, origin, source, reference string
	}{
		{"server path, no source", "server", "", outside},
		{"server path, upload source", "server", "upload", outside},
		{"server path behind the engine", "server", "", "engine:" + outside},
		{"server path beside the artifact directory", "server", "upload", filepath.Join(a.handlers.d.Benchmarks.ArtifactDir, "..", "tokenizer-123.json")},
		{"server file in the artifact directory that upload did not name", "server", "upload", filepath.Join(a.handlers.d.Benchmarks.ArtifactDir, "detail.jsonl.gz")},
		{"relative path from the server", "server", "upload", "tokenizer.json"},
		{"uploaded name that does not exist", "server", "upload", filepath.Join(dir, "tokenizer-missing.json")},
		{"uploaded name that links out of the directory", "server", "upload", linked},
		{"uploaded tokenizer spelled with a dot segment", "server", "upload", dir + "/./tokenizer-123.json"},
		{"uploaded tokenizer spelled with a double slash", "server", "upload", dir + "//tokenizer-123.json"},
		{"artifact reference the server cannot resolve yet", "server", "upload", "artifact://tokenizer-123.json"},
		{"node path spelled with a dot segment", node.UUID, "upload", "/models/./m/tokenizer.json"},
		{"artifact reference from a node", node.UUID, "upload", "artifact://tokenizer-123.json"},
		{"relative path from a node", node.UUID, "upload", "models/tokenizer.json"},
		{"unknown scheme", node.UUID, "upload", "s3://bucket/tokenizer.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"name": "unmanaged tokenizer", "target_kind": "instance", "deployment_id": dep.ID, "load_origin": tc.origin, "tokenizer_ref": tc.reference, "allow_conflict": true}
			if tc.source != "" {
				body["tokenizer_source"] = tc.source
			}
			raw, _ := json.Marshal(body)
			before, err := a.store.InTenant(store.DefaultTenantID).ListBenchmarkRuns()
			if err != nil {
				t.Fatal(err)
			}
			rec := a.create(t, string(raw))
			var wire struct {
				Code   string            `json:"code"`
				Params map[string]string `json:"params"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
				t.Fatalf("status=%d body=%s: %v", rec.Code, rec.Body.String(), err)
			}
			if rec.Code != http.StatusBadRequest || wire.Code != ErrorBenchmarkTokenizerNotManaged || wire.Params["tokenizer_ref"] != tc.reference {
				t.Fatalf("status=%d body=%s, want 400 %s naming the reference", rec.Code, rec.Body.String(), ErrorBenchmarkTokenizerNotManaged)
			}
			after, err := a.store.InTenant(store.DefaultTenantID).ListBenchmarkRuns()
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before) {
				t.Fatalf("refused request persisted %d runs", len(after)-len(before))
			}
		})
	}
	for _, tc := range []struct {
		name, origin, source, reference string
	}{
		{"node path from its node", node.UUID, "upload", "/models/m/tokenizer.json"},
		{"node path behind the engine", node.UUID, "", "engine:/models/m/tokenizer.json"},
		{"node path shaped like a server upload", node.UUID, "upload", "/srv/benchmark-artifacts/tokenizer-x.json"},
		{"uploaded tokenizer from the server", "server", "upload", managed},
		{"uploaded tokenizer behind the engine from the server", "server", "", "engine:" + managed},
		{"repository behind the engine from the server", "server", "", "engine:hf://org/model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"name": "usable tokenizer", "target_kind": "instance", "deployment_id": dep.ID, "load_origin": tc.origin, "tokenizer_ref": tc.reference, "allow_conflict": true}
			if tc.source != "" {
				body["tokenizer_source"] = tc.source
			}
			raw, _ := json.Marshal(body)
			rec := a.create(t, string(raw))
			var created benchmarkDTO
			if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &created) != nil || created.TokenizerRef != tc.reference {
				t.Fatalf("status=%d body=%s, want 202 keeping %q", rec.Code, rec.Body.String(), tc.reference)
			}
		})
	}
}
