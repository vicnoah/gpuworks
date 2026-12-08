package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"gpuworks.ai/gpuworks/internal/benchrun"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/pkg/bench/loadgen"
)

// vocabularyEngine answers as a vLLM instance does: tokenize and detokenize at
// the root, with a vocabulary of 4000 ids (a larger one is refused with 400,
// as vLLM refuses an id past its vocabulary), id 3 a newline, and streamed
// chat completions under /v1. It keeps the path and model of each request.
// engineRequest is a request the engine saw: its path and the model it named.
type engineRequest struct{ path, model string }

func vocabularyEngine(mu *sync.Mutex, seen *[]engineRequest) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Model  string `json:"model"`
			Tokens []int  `json:"tokens"`
		}
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		*seen = append(*seen, engineRequest{r.URL.Path, body.Model})
		mu.Unlock()
		switch r.URL.Path {
		case "/tokenize":
			_, _ = io.WriteString(w, `{"count":1,"max_model_len":4096,"tokens":[3],"token_strs":null}`)
		case "/detokenize":
			var b strings.Builder
			for _, id := range body.Tokens {
				if id >= 4000 {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"object":"error","message":"out of vocabulary"}`)
					return
				}
				if id == 3 {
					b.WriteString("\n")
				} else {
					fmt.Fprintf(&b, " t%d", id)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"prompt": b.String()})
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			for _, piece := range []string{"a", "b", "c"} {
				_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"`+piece+`"}}]}`+"\n\n")
				w.(http.Flusher).Flush()
			}
			_, _ = io.WriteString(w, `data: {"choices":[],"usage":{"prompt_tokens":8,"completion_tokens":3}}`+"\n\ndata: [DONE]\n\n")
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"detail":"Not Found"}`)
		}
	})
}

// GWKS-866: a server-origin evaluation of a managed deployment's instance
// reaches it through the playground (base URL <loopback>/api/v1/playground)
// and, with the engine's tokenizer named, first asks the target for it. The
// evaluation here is the real one (benchrun.Execute) against the real
// playground handler, mounted where the management API mounts it, behind a
// signed-in caller; the sign-in itself is the management API's and is tested
// there. The tokenizer loads through the playground's tokenize routes and
// the measured requests run.
//
// go test ./internal/server/proxy -run '^TestServerOriginEvaluationLoadsTheEngineTokenizerThroughThePlayground$'
func TestServerOriginEvaluationLoadsTheEngineTokenizerThroughThePlayground(t *testing.T) {
	var mu sync.Mutex
	var seen []engineRequest
	p, _, _, depID, closeUpstream := newAccountingProxy(t, vocabularyEngine(&mu, &seen))
	defer closeUpstream()
	dep, err := storeOf(p.store).GetDeployment(depID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storeOf(p.store).SetModelInferenceConfig(dep.ModelID, `[{"type":"openai.chat"}]`, `["text"]`); err != nil {
		t.Fatal(err)
	}
	servedUnder(t, p, "/runtime/model")
	playground := p.PlaygroundHandler(nil)
	mux := http.NewServeMux()
	mux.Handle("/api/v1/playground/v1/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.WithClaims(r.Context(), auth.Claims{UserID: 1, Username: "admin", Role: "admin"}))
		playground(w, r)
	}))
	server := httptest.NewServer(mux)
	defer server.Close()

	var reported sync.Mutex
	var statuses []proto.BenchmarkStatus
	benchrun.Execute(context.Background(), benchrun.Run{
		ID: 12, Model: "omni", TokenizerRef: benchrun.EngineTokenizerRef,
		Client: loadgen.Client{
			BaseURL: server.URL + "/api/v1/playground",
			Header:  http.Header{loadgen.BenchmarkRunHeader: []string{"12"}},
		},
		Dataset: json.RawMessage(`{"kind":"random"}`),
		Search:  json.RawMessage(`{"concurrency":1,"isl":[8],"osl":[3],"requests_per_point_multiplier":1}`),
	}, benchrun.Hooks{
		Report: func(st proto.BenchmarkStatus) { reported.Lock(); statuses = append(statuses, st); reported.Unlock() },
		Warn:   func(code string) { t.Errorf("warning %s", code) },
	})
	reported.Lock()
	defer reported.Unlock()
	if len(statuses) == 0 {
		t.Fatal("the evaluation reported nothing")
	}
	if last := statuses[len(statuses)-1]; last.State != "done" {
		t.Fatalf("the evaluation ended %s: %s", last.State, last.Message)
	}

	mu.Lock()
	defer mu.Unlock()
	counts := map[string]int{}
	for _, s := range seen {
		if s.model != "/runtime/model" {
			t.Errorf("%s reached the engine for model %q, want the engine's name", s.path, s.model)
		}
		counts[s.path]++
	}
	if counts["/tokenize"] != 1 || counts["/detokenize"] == 0 || counts["/v1/chat/completions"] == 0 || len(counts) != 3 {
		t.Fatalf("the engine saw %v", counts)
	}
}
