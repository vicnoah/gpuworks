package aihelpertest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/aihelper"
)

// The streamed form reads back, through the real stream client, as the same
// turn the whole completion describes.
func TestStreamedReadsBackAsTheWholeTurn(t *testing.T) {
	whole := `{"choices":[{"message":{"role":"assistant","content":"hi","tool_calls":[{"id":"c0","type":"function","function":{"name":"call_api","arguments":"{\"path\":\"/x\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { WriteCompletion(w, true, whole) }))
	defer srv.Close()
	msg, usage, err := aihelper.NewClient(aihelper.Endpoint{BaseURL: srv.URL}, "127.0.0.1").ChatStream(context.Background(), nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "hi" || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "c0" || msg.ToolCalls[0].Function.Arguments != `{"path":"/x"}` || usage.PromptTokens != 3 {
		t.Fatalf("msg %+v usage %+v", msg, usage)
	}
	if got := Streamed("data: x\n\n"); got != "data: x\n\n" {
		t.Fatalf("non-completion changed: %q", got)
	}
}
