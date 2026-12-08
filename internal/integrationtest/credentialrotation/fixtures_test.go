package credentialrotation

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/aihelper"
	"gpuworks.ai/gpuworks/internal/server/aihelper/aihelpertest"
)

func newHTTPServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

// traceCollector is an OTLP/HTTP receiver: it takes only gzip'd JSON at
// /v1/traces, as the exporter sends, and records the string attributes of
// every span, which carry the gateway's request ids.
type traceCollector struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (c *traceCollector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/traces" || r.Header.Get("Content-Encoding") != "gzip" {
		http.Error(w, "invalid OTLP request", http.StatusBadRequest)
		return
	}
	reader, err := gzip.NewReader(r.Body)
	if err != nil {
		http.Error(w, "invalid gzip", http.StatusBadRequest)
		return
	}
	defer reader.Close()
	var document struct {
		Resources []struct {
			Scopes []struct {
				Spans []struct {
					Attributes []struct {
						Key   string `json:"key"`
						Value struct {
							Text string `json:"stringValue"`
						} `json:"value"`
					} `json:"attributes"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if json.NewDecoder(reader).Decode(&document) != nil {
		http.Error(w, "invalid OTLP JSON", http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	for _, resource := range document.Resources {
		for _, scope := range resource.Scopes {
			for _, span := range scope.Spans {
				for _, attr := range span.Attributes {
					if attr.Value.Text != "" {
						c.ids[attr.Value.Text] = true
					}
				}
			}
		}
	}
	c.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (c *traceCollector) has(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ids[id]
}

// toolCallingLLM is an OpenAI-compatible chat endpoint for the assistant: it
// answers the first turn of a question with one call_api tool call for path
// and the turn that carries the tool's reply with a final answer, keeping
// that reply. It refuses a request that is not a chat request.
type toolCallingLLM struct {
	mu      sync.Mutex
	path    string
	replies []string
}

func (l *toolCallingLLM) ask(path string) {
	l.mu.Lock()
	l.path, l.replies = path, nil
	l.mu.Unlock()
}

func (l *toolCallingLLM) toolReplies() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.replies...)
}

func (l *toolCallingLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req aihelper.ChatRequest
	// The assistant's client posts to <base>/chat/completions with the
	// configured key (the M-row config names "scripted-key").
	if r.Header.Get("Authorization") != "Bearer scripted-key" {
		http.Error(w, `{"error":{"message":"invalid api key"}}`, http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) == 0 {
		http.Error(w, "not a chat request", http.StatusBadRequest)
		return
	}
	var tools []string
	for _, m := range req.Messages {
		if m.Role == "tool" {
			tools = append(tools, m.Content)
		}
	}
	l.mu.Lock()
	l.replies = tools
	path := l.path
	l.mu.Unlock()
	if len(tools) > 0 {
		aihelpertest.WriteCompletion(w, req.Stream, `{"choices":[{"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		return
	}
	args, _ := json.Marshal(fmt.Sprintf(`{"path":%q,"limit":50}`, path))
	aihelpertest.WriteCompletion(w, req.Stream, fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c0","type":"function","function":{"name":"call_api","arguments":%s}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`, args))
}
