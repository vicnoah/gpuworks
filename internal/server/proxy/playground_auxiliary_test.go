package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/server/uxrecord"
	"gpuworks.ai/gpuworks/pkg/bench/loadgen"
)

func postPlayground(p *Proxy, method, path, body string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(auth.WithClaims(req.Context(), auth.Claims{UserID: 1, Username: "admin", Role: "admin"}))
	req.Header.Set("Content-Type", "application/json")
	for name, values := range header {
		for _, value := range values {
			req.Header.Add(name, value) // canonical, as a client's header arrives
		}
	}
	rec := httptest.NewRecorder()
	p.PlaygroundHandler(nil)(rec, req)
	return rec
}

// GWKS-866: a server-origin evaluation reaches a managed deployment through
// the playground, and asks it for the engine's tokenizer at
// /api/v1/playground/v1/tokenize. The playground serves the auxiliary routes
// as /v1 does - to the engine's root, under the engine's model name, not as
// traffic - although they are in no deployment's contract, which still
// bounds every inference path.
//
// go test ./internal/server/proxy -run '^TestPlaygroundServesTokenizeAsTheGatewayDoes$'
func TestPlaygroundServesTokenizeAsTheGatewayDoes(t *testing.T) {
	var mu sync.Mutex
	var seen []seenRequest
	p, acct, _, depID, closeUpstream := newAccountingProxy(t, tokenizeUpstream(&mu, &seen))
	defer closeUpstream()
	var records []uxrecord.Request
	p.SetRequestSink(func(r uxrecord.Request) { records = append(records, r) })
	dep, err := storeOf(p.store).GetDeployment(depID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storeOf(p.store).SetModelInferenceConfig(dep.ModelID, `[{"type":"openai.chat"}]`, `["text"]`); err != nil {
		t.Fatal(err)
	}
	servedUnder(t, p, "/runtime/model")

	// What an evaluation's tokenizer sends: the run's mark rides along.
	evaluation := http.Header{loadgen.BenchmarkRunHeader: []string{"12"}}
	rec := postPlayground(p, http.MethodPost, "/api/v1/playground/v1/tokenize", `{"model":"omni","prompt":"Hello world"}`, evaluation)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"count":2,"max_model_len":40960,"tokens":[9707,1879],"token_strs":null}` {
		t.Fatalf("tokenize = %d %s", rec.Code, rec.Body)
	}
	// Pinned to the instance the evaluation describes, as other playground requests may be.
	rec = postPlayground(p, http.MethodPost, "/api/v1/playground/v1/detokenize", `{"model":"omni","tokens":[9707,1879]}`, http.Header{instanceHeader: []string{"omni-instance"}})
	if rec.Code != http.StatusOK || rec.Body.String() != `{"prompt":"Hello world"}` {
		t.Fatalf("detokenize = %d %s", rec.Code, rec.Body)
	}
	want := []seenRequest{
		{http.MethodPost, "/tokenize", `{"model":"/runtime/model","prompt":"Hello world"}`},
		{http.MethodPost, "/detokenize", `{"model":"/runtime/model","tokens":[9707,1879]}`},
	}
	mu.Lock()
	got := append([]seenRequest(nil), seen...)
	mu.Unlock()
	if len(got) != len(want) {
		t.Fatalf("the engine saw %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("request %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	assertUnaccounted(t, p, acct, depID, records)

	// Only POST, as on /v1.
	rec = postPlayground(p, http.MethodGet, "/api/v1/playground/v1/tokenize?model=omni", "", nil)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET tokenize = %d allow=%q %s", rec.Code, rec.Header().Get("Allow"), rec.Body)
	}
	// The contract still bounds inference: an operation the deployment does
	// not declare is refused without reaching the engine.
	rec = postPlayground(p, http.MethodPost, "/api/v1/playground/v1/embeddings", `{"model":"omni","input":"x"}`, nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "MODEL_ROUTE_NOT_EXPOSED") {
		t.Fatalf("embeddings = %d %s", rec.Code, rec.Body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != len(want) {
		t.Fatalf("a refused request reached the engine: %+v", seen[len(want):])
	}
}

// A deployment with tokenize turned off refuses it on the playground with the
// same answer /v1 gives, and the engine is not asked.
//
// go test ./internal/server/proxy -run '^TestPlaygroundTokenizeTurnedOffIsNotForwarded$'
func TestPlaygroundTokenizeTurnedOffIsNotForwarded(t *testing.T) {
	var mu sync.Mutex
	var seen []seenRequest
	p, acct, _, depID, closeUpstream := newAccountingProxy(t, tokenizeUpstream(&mu, &seen))
	defer closeUpstream()
	var records []uxrecord.Request
	p.SetRequestSink(func(r uxrecord.Request) { records = append(records, r) })
	if err := storeOf(p.store).SetDeploymentTokenize(depID, false); err != nil {
		t.Fatal(err)
	}
	p.routes.rebuild()
	for _, tc := range []struct {
		path   string
		header http.Header
	}{
		{path: "/v1/tokenize"},
		{path: "/v1/detokenize", header: http.Header{instanceHeader: []string{"omni-instance"}}},
	} {
		rec := postPlayground(p, http.MethodPost, "/api/v1/playground"+tc.path, `{"model":"omni","prompt":"x","tokens":[1]}`, tc.header)
		want := `{"error":{"message":"deployment omni does not expose POST ` + tc.path + `: tokenize is turned off for it","type":"not_found_error","code":"TOKENIZE_DISABLED","param":null,"params":{"method":"POST","model":"omni","path":"` + tc.path + `"}}}` + "\n"
		if rec.Code != http.StatusNotFound || rec.Body.String() != want {
			t.Fatalf("%s = %d %s", tc.path, rec.Code, rec.Body)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 0 {
		t.Fatalf("the engine was asked: %+v", seen)
	}
	assertUnaccounted(t, p, acct, depID, records)
}

// A playground tokenize request pinned to an instance (instanceHeader) is
// served by that instance, whichever of the deployment's replicas it names; a
// pin to an instance the deployment does not have is refused with the answer
// a pinned playground chat request gets.
//
// go test ./internal/server/proxy -run '^TestPlaygroundTokenizeFollowsTheInstancePin$'
func TestPlaygroundTokenizeFollowsTheInstancePin(t *testing.T) {
	var mu sync.Mutex
	var hosts []string
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.URL.Path+" "+r.Host)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":1,"max_model_len":4096,"tokens":[3],"token_strs":null}`)
	})
	p, _, _, depID, closeUpstream := newAccountingProxyFor(t, upstream, &store.Deployment{Engine: "vllm", Replicas: 2})
	defer closeUpstream()
	st := storeOf(p.store)
	first, err := st.InstanceByUUID("omni-instance")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "omni-2", DeploymentID: depID, NodeID: first.NodeID, State: proto.InstRunning, APIPort: 30001, Ports: "[30001]"}); err != nil {
		t.Fatal(err)
	}
	p.routes.rebuild()

	// Each replica in turn, so a request that ignored the pin could not land
	// on the one named every time.
	pins := []struct{ instance, host string }{
		{"omni-2", "127.0.0.1:30001"},
		{"omni-instance", "127.0.0.1:30000"},
		{"omni-2", "127.0.0.1:30001"},
		{"omni-instance", "127.0.0.1:30000"},
	}
	var want []string
	for _, pin := range pins {
		rec := postPlayground(p, http.MethodPost, "/api/v1/playground/v1/tokenize", `{"model":"omni","prompt":"\n"}`, http.Header{instanceHeader: []string{pin.instance}})
		if rec.Code != http.StatusOK {
			t.Fatalf("tokenize pinned to %s = %d %s", pin.instance, rec.Code, rec.Body)
		}
		want = append(want, "/tokenize "+pin.host)
	}
	mu.Lock()
	got := append([]string(nil), hosts...)
	mu.Unlock()
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Fatalf("the engines saw %v, want %v", got, want)
	}
	if n := p.balancer.inflight("omni-2"); n != 0 {
		t.Errorf("the pinned replica's lease was not given back: inflight %d", n)
	}

	unknown := http.Header{instanceHeader: []string{"omni-gone"}}
	chat := postPlayground(p, http.MethodPost, "/api/v1/playground/v1/chat/completions", `{"model":"omni","messages":[{"role":"user","content":"x"}]}`, unknown)
	tokenize := postPlayground(p, http.MethodPost, "/api/v1/playground/v1/tokenize", `{"model":"omni","prompt":"x"}`, unknown)
	if chat.Code != http.StatusNotFound || tokenize.Code != chat.Code || tokenize.Body.String() != chat.Body.String() {
		t.Fatalf("pinned to an unknown instance: tokenize %d %s, chat %d %s", tokenize.Code, tokenize.Body, chat.Code, chat.Body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hosts) != len(pins) {
		t.Fatalf("a refused request reached an engine: %v", hosts[len(pins):])
	}
}
