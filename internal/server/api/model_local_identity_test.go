package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/inferencecatalog"
	"gpuworks.ai/gpuworks/internal/server/inferencecatalog/seed"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/pkg/model/modelmetadata"
)

// localIdentityHandlers is a server whose catalog holds the built-in entries
// for qwen/qwen3-0.6b and dahye58/qwen3-0.6b-json-sft, as the seed writes
// them, and whose node answers register_path as the agent does: the path it
// was asked for, cleaned and not resolved (internal/agent/app
// rpcRegisterPath), which the agent's own test checks against directories laid
// out as the download tools leave them.
func localIdentityHandlers(t *testing.T) (*apiHandlers, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "models.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	catalog, err := seed.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	var entries []inferencecatalog.InferenceModel
	for _, entry := range catalog.Models {
		if entry.ModelID == "qwen/qwen3-0.6b" || entry.ModelID == "dahye58/qwen3-0.6b-json-sft" {
			entries = append(entries, entry)
		}
	}
	if len(entries) != 2 {
		t.Fatalf("seed entries = %d, want 2", len(entries))
	}
	rows, err := inferencecatalog.ToFlatStoreModels(inferencecatalog.FlatCatalog{Models: entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReconcileInferenceCatalog(rows); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RegisterNode("node", store.HashToken("token"), "node"); err != nil {
		t.Fatal(err)
	}
	config := `{"architectures":["Qwen3ForCausalLM"],"torch_dtype":"bfloat16","max_position_embeddings":40960}`
	return &apiHandlers{d: Deps{Store: st, CallNode: func(_ context.Context, _, method string, params any) (json.RawMessage, error) {
		if method != proto.RPCModelInspectDir {
			t.Fatalf("unexpected RPC %s", method)
		}
		// The agent answers with the path cleaned (rpcInspectModelDir), and a
		// complete model the server admits without force.
		path := filepath.Clean(params.(map[string]any)["path"].(string))
		return json.Marshal(modelmetadata.DirInspection{Path: path, SizeBytes: 1519210494, Report: modelmetadata.Report{
			Entries: []modelmetadata.Entry{{Path: ".", Format: "transformers"}}, ConfigRaw: config, Tasks: []string{"text-generation"},
		}})
	}}}, st
}

func previewLocalJSON(t *testing.T, h *apiHandlers, path string) map[string]json.RawMessage {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"node_uuid": "node", "path": path})
	recorder := httptest.NewRecorder()
	h.previewLocalModel(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/models/local/preview", strings.NewReader(string(body))))
	if recorder.Code != http.StatusOK {
		t.Fatalf("preview %s = %d %s", path, recorder.Code, recorder.Body.String())
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	return wire
}

// GWKS-823: a directory registered from a node took only its last component as
// the model ID, so /models/Qwen/Qwen3-0.6B became "Qwen3-0.6B" and no template
// recognized it.
func TestLocalPreviewDerivesTheModelIDTheCatalogKnows(t *testing.T) {
	h, _ := localIdentityHandlers(t)
	for _, tc := range []struct {
		name, path, wantID string
	}{
		{name: "the platform's own <org>/<name> layout", path: "/opt/host/gpuworks/models/Qwen/Qwen3-0.6B", wantID: "Qwen/Qwen3-0.6B"},
		{name: "a ModelScope cache that writes . as ___", path: "/root/.cache/modelscope/hub/models/Qwen/Qwen3-0___6B/", wantID: "Qwen/Qwen3-0.6B"},
		{name: "a Hugging Face cache snapshot", path: "/root/.cache/huggingface/hub/models--Qwen--Qwen3-0.6B/snapshots/c1899de289a04d12100db370d81485cdf75e47ca", wantID: "Qwen/Qwen3-0.6B"},
		{name: "a Hugging Face cache snapshot of a repository the catalog does not have", path: "/hub/models--Acme--Tiny-Chat/snapshots/0123456789abcdef0123456789abcdef01234567", wantID: "Acme/Tiny-Chat"},
		{name: "an org the catalog does not pair with the name", path: "/data/models/someone/my-finetune", wantID: "my-finetune"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := previewLocalJSON(t, h, tc.path)
			want, _ := json.Marshal(tc.wantID)
			if string(wire["source_id"]) != string(want) || string(wire["name"]) != string(want) {
				t.Fatalf("source_id=%s name=%s, want %s", wire["source_id"], wire["name"], want)
			}
			if hint, ok := wire["source_id_hint"]; ok {
				t.Fatalf("source_id_hint = %s, want the key absent", hint)
			}
		})
	}
}

func TestLocalPreviewSuggestsTheOneCatalogRepositoryNamedLikeTheDirectory(t *testing.T) {
	h, _ := localIdentityHandlers(t)
	wire := previewLocalJSON(t, h, "/opt/models/Qwen3-0.6B")
	if string(wire["source_id"]) != `"Qwen3-0.6B"` {
		t.Fatalf("source_id = %s, want the directory name: a suggestion is never filled in", wire["source_id"])
	}
	const want = `{"code":"LOCAL_MODEL_ID_FROM_DIRECTORY_NAME","params":{"directory":"Qwen3-0.6B","repo":"Qwen/Qwen3-0.6B"},"message":"The model ID is the directory name Qwen3-0.6B, which no template recognizes. The template library has Qwen/Qwen3-0.6B; if this directory holds that model, change the model ID to it so deployments can recommend its templates."}`
	if got := string(wire["source_id_hint"]); got != want {
		t.Fatalf("source_id_hint =\n%s\nwant\n%s", got, want)
	}
}

func TestLocalRegistrationRecordsTheDerivedIDUnlessTheRequestNamesOne(t *testing.T) {
	h, st := localIdentityHandlers(t)
	register := func(body string) string {
		t.Helper()
		recorder := httptest.NewRecorder()
		h.registerLocalModel(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/models/local", strings.NewReader(body)))
		if recorder.Code != http.StatusCreated {
			t.Fatalf("register %s = %d %s", body, recorder.Code, recorder.Body.String())
		}
		var out struct {
			ID uint `json:"id"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		m, err := st.GetModel(out.ID)
		if err != nil {
			t.Fatal(err)
		}
		return m.SourceID
	}
	if got := register(`{"node_uuid":"node","path":"/opt/host/gpuworks/models/Qwen/Qwen3-0.6B"}`); got != "Qwen/Qwen3-0.6B" {
		t.Fatalf("registered source_id = %q, want the derived Qwen/Qwen3-0.6B", got)
	}
	if got := register(`{"node_uuid":"node","path":"/opt/other/Qwen3-0.6B","source_id":"local/qwen3-test","name":"qwen3 test"}`); got != "local/qwen3-test" {
		t.Fatalf("registered source_id = %q, want the one the request named", got)
	}
}

// Registering a node path again is how its metadata is refreshed
// (LOCAL_MODEL_METADATA_REFRESH), so a directory already registered keeps its
// model: one registered before the identity rules, under its directory name,
// is not given the derived ID and registered a second time beside itself. The
// same path on another node is another directory and gets the rules.
func TestRegisteringADirectoryAgainKeepsItsModel(t *testing.T) {
	h, st := localIdentityHandlers(t)
	register := func(body string) uint {
		t.Helper()
		recorder := httptest.NewRecorder()
		h.registerLocalModel(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/models/local", strings.NewReader(body)))
		if recorder.Code != http.StatusCreated {
			t.Fatalf("register %s = %d %s", body, recorder.Code, recorder.Body.String())
		}
		var out struct {
			ID uint `json:"id"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.ID
	}
	const path = "/data/Qwen/Qwen3-0.6B"
	old := register(`{"node_uuid":"node","path":"` + path + `","source_id":"Qwen3-0.6B","name":"qwen small"}`)

	// The same directory written another way is the same directory: it is
	// looked up by the path the agent answers with, cleaned as registration
	// stored it, not as the request spelled it.
	for _, spelled := range []string{path, path + "/", "/data/Qwen//Qwen3-0.6B", "/data/./Qwen/Qwen3-0.6B/"} {
		wire := previewLocalJSON(t, h, spelled)
		if string(wire["source_id"]) != `"Qwen3-0.6B"` || string(wire["name"]) != `"qwen small"` {
			t.Fatalf("preview %s: source_id=%s name=%s, want the registered model's", spelled, wire["source_id"], wire["name"])
		}
		if hint, ok := wire["source_id_hint"]; ok {
			t.Fatalf("preview %s: source_id_hint = %s, want the key absent", spelled, hint)
		}
		if again := register(`{"node_uuid":"node","path":"` + spelled + `"}`); again != old {
			t.Fatalf("registering %s again made model %d beside %d", spelled, again, old)
		}
	}
	var local int64
	if err := st.DB().Model(&store.Model{}).Where("source = ?", "local").Count(&local).Error; err != nil {
		t.Fatal(err)
	}
	if local != 1 {
		t.Fatalf("%d local models, want 1", local)
	}

	if _, err := st.RegisterNode("node-b", store.HashToken("token-b"), "node-b"); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	h.previewLocalModel(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/models/local/preview", strings.NewReader(`{"node_uuid":"node-b","path":"`+path+`"}`)))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"source_id":"Qwen/Qwen3-0.6B"`) {
		t.Fatalf("preview on another node = %d %s, want the derived ID", recorder.Code, recorder.Body.String())
	}
}
