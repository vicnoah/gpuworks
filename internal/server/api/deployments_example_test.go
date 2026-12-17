package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/inferenceapi"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// exampleDeployment is a deployment serving as served whose model declares
// operations (a JSON array as the model row stores it).
func exampleDeployment(t *testing.T, st *store.Store, served, operations string) *store.Deployment {
	t.Helper()
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/" + served, Revision: "main", Name: served, Operations: operations})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{Name: served, ServedName: served, ModelID: model.ID, Engine: "vllm"})
	if err != nil {
		t.Fatal(err)
	}
	return dep
}

func getExample(t *testing.T, h *apiHandlers, id uint, query string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/v1/deployments/" + strconv.FormatUint(uint64(id), 10) + "/example" + query
	rec := httptest.NewRecorder()
	h.getDeploymentExample(rec, withURLParam(httptest.NewRequest(http.MethodGet, path, nil), "id", strconv.FormatUint(uint64(id), 10)))
	return rec
}

// GET /deployments/{id}/example answers the request for the operation the
// model declares first, in the model's own order, as BuildExample renders it
// for the served name and the base URL asked for: a realtime model a
// WebSocket call, a chat model a chat call - never chat for every model.
func TestDeploymentExampleIsTheFirstDeclaredOperation(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "deployment_example"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &apiHandlers{d: Deps{Store: st}}

	realtime := exampleDeployment(t, st, "voice", `[{"type":"openai.realtime"},{"type":"openai.chat"}]`)
	rec := getExample(t, h, realtime.ID, "?base_url="+url.QueryEscape("https://gpu.example.com:8443"))
	if rec.Code != http.StatusOK {
		t.Fatalf("realtime = %d %s", rec.Code, rec.Body.String())
	}
	at, _ := inferenceapi.ParseExampleBaseURL("https://gpu.example.com:8443")
	want, err := inferenceapi.BuildExampleAt(inferenceapi.Operation{Type: inferenceapi.OperationRealtime}, "voice", at)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, _ := json.Marshal(want)
	if got := rec.Body.String(); got != string(wantJSON)+"\n" && got != string(wantJSON) {
		t.Fatalf("realtime body = %s, want %s", got, wantJSON)
	}
	const realtimeWire = `{"request":{"method":"GET","endpoint":"/v1/realtime"},"curl":"websocat wss://gpu.example.com:8443/v1/realtime?model=voice -H=\"Authorization: Bearer $GPUWORKS_API_KEY\"","python":`
	if got := rec.Body.String(); len(got) < len(realtimeWire) || got[:len(realtimeWire)] != realtimeWire {
		t.Fatalf("realtime wire = %s", got)
	}

	chat := exampleDeployment(t, st, "assistant", `[{"type":"openai.chat"}]`)
	rec = getExample(t, h, chat.ID, "?base_url="+url.QueryEscape("http://localhost:8800"))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("chat = %d %s", rec.Code, rec.Body.String())
	}
	request, _ := json.Marshal(body["request"])
	if want := `{"body":{"messages":[{"content":"Hello","role":"user"}],"model":"assistant","stream":true},"content_type":"application/json","endpoint":"/v1/chat/completions","method":"POST"}`; string(request) != want {
		t.Fatalf("chat request = %s, want %s", request, want)
	}
	if curl, _ := body["curl"].(string); curl[:len(`curl -X POST "http://localhost:8800/v1/chat/completions"`)] != `curl -X POST "http://localhost:8800/v1/chat/completions"` {
		t.Fatalf("chat curl = %s", curl)
	}

	// Without a base URL the example reads the environment, as the
	// playground's do.
	rec = getExample(t, h, chat.ID, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &body); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("chat without base_url = %d %s", rec.Code, rec.Body.String())
	}
	if curl, _ := body["curl"].(string); curl[:len(`curl -X POST "$GPUWORKS_URL/v1/chat/completions"`)] != `curl -X POST "$GPUWORKS_URL/v1/chat/completions"` {
		t.Fatalf("chat curl without base_url = %s", curl)
	}
}

// A base URL that is not an http or https origin is a 400 naming the cap; a
// model that declares no operation is a 409 naming the model; an unknown
// deployment is a 404.
func TestDeploymentExampleRefusals(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "deployment_example_refusals"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &apiHandlers{d: Deps{Store: st}}
	chat := exampleDeployment(t, st, "assistant", `[{"type":"openai.chat"}]`)
	for _, base := range []string{"https://gpu.example.com/console", "ftp://gpu.example.com", "https://gpu.example.com?x=1", "https://user@gpu.example.com", "gpu.example.com"} {
		rec := getExample(t, h, chat.ID, "?base_url="+url.QueryEscape(base))
		if want := `{"code":"DEPLOYMENT_EXAMPLE_BASE_URL_INVALID","error":"base_url must be an http or https origin (scheme and host only)","params":{"max_length":512}}`; rec.Code != http.StatusBadRequest || rec.Body.String() != want+"\n" && rec.Body.String() != want {
			t.Fatalf("base_url %q = %d %s, want 400 %s", base, rec.Code, rec.Body.String(), want)
		}
	}
	for _, operations := range []string{`[]`, ``, `not json`} {
		none := exampleDeployment(t, st, "silent"+strconv.Itoa(len(operations)), operations)
		rec := getExample(t, h, none.ID, "?base_url="+url.QueryEscape("http://localhost"))
		want := `{"code":"DEPLOYMENT_OPERATIONS_UNDECLARED","error":"the deployment's model declares no inference operation","params":{"model":"` + none.ServedName + `"}}`
		if rec.Code != http.StatusConflict || rec.Body.String() != want+"\n" && rec.Body.String() != want {
			t.Fatalf("operations %q = %d %s, want 409 %s", operations, rec.Code, rec.Body.String(), want)
		}
	}
	if rec := getExample(t, h, 9999, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown deployment = %d %s", rec.Code, rec.Body.String())
	}
}

// A read that fails is the server's error, a 500 with the reason: a model
// row the database could not read is not a model that declares nothing (409
// DEPLOYMENT_OPERATIONS_UNDECLARED), and a deployment it could not read is
// not an unknown one (404). Only a row that is not there answers those.
func TestDeploymentExampleReadFailureIsAServerError(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "deployment_example_read_failure"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &apiHandlers{d: Deps{Store: st}}
	chat := exampleDeployment(t, st, "assistant", `[{"type":"openai.chat"}]`)

	for _, table := range []string{"models", "deployments"} {
		hook := "test:example-read-failure-" + table
		if err := st.DB().Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == table {
				_ = tx.AddError(errors.New("disk I/O error"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		rec := getExample(t, h, chat.ID, "")
		if err := st.DB().Callback().Query().Remove(hook); err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s read failure body %q: %v", table, rec.Body.String(), err)
		}
		if rec.Code != http.StatusInternalServerError || body["code"] != "INTERNAL_ERROR" || !strings.Contains(body["error"].(string), "disk I/O error") {
			t.Fatalf("%s read failure = %d %s, want 500 INTERNAL_ERROR with the reason", table, rec.Code, rec.Body.String())
		}
	}

	// A model row that is gone is still a model that declares nothing.
	if err := st.DB().Exec("DELETE FROM models WHERE id = ?", chat.ModelID).Error; err != nil {
		t.Fatal(err)
	}
	want := `{"code":"DEPLOYMENT_OPERATIONS_UNDECLARED","error":"the deployment's model declares no inference operation","params":{"model":""}}`
	if rec := getExample(t, h, chat.ID, ""); rec.Code != http.StatusConflict || rec.Body.String() != want+"\n" {
		t.Fatalf("model gone = %d %s, want 409 %s", rec.Code, rec.Body.String(), want)
	}
}

// A callable deployment whose model declares no operation but whose template
// declares routes of its own interface is called on its first route, at the
// deployment's own address.
func TestDeploymentExampleOfARoutesOnlyDeploymentIsItsFirstRoute(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "deployment_example_routes"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &apiHandlers{d: Deps{Store: st}}
	model, err := st.UpsertModel(&store.Model{Source: "local", SourceID: "demo/bianque", Revision: "main", Name: "bianque"})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{Name: "bianque", ServedName: "bianque", ModelID: model.ID, Engine: "callable",
		CatalogSelectionSnapshot: `{"api":{"operations":[],"routes":[{"name":"inference","path":"/api/v4/bianque-inference"}]}}`})
	if err != nil {
		t.Fatal(err)
	}
	rec := getExample(t, h, dep.ID, "?base_url="+url.QueryEscape("http://gw.example.com:8800"))
	const wire = `{"request":{"method":"POST","endpoint":"/serve/bianque/api/v4/bianque-inference","content_type":"application/json","body":{}},"curl":"curl -X POST \"http://gw.example.com:8800/serve/bianque/api/v4/bianque-inference\" \\\n  -H \"Authorization: Bearer $GPUWORKS_API_KEY\" \\\n  -H \"Content-Type: application/json\" \\\n  --data '{}'","python":`
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), wire) {
		t.Fatalf("example = %d %s", rec.Code, rec.Body.String())
	}
}
