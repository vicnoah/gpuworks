// Package aihelpertest helps tests stand in for an OpenAI-compatible chat
// endpoint the way a real one answers.
package aihelpertest

import (
	"encoding/json"
	"net/http"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/aihelper"
)

// WriteCompletion answers a chat request with whole, a complete
// (non-streamed) chat completion: as is when the request did not ask to
// stream, and as the SSE stream a real endpoint sends for it when it did.
func WriteCompletion(w http.ResponseWriter, stream bool, whole string) {
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(whole))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte(Streamed(whole)))
}

// Streamed is a whole chat completion as an endpoint streams it: the content
// and each tool call as deltas, the finish reason, a usage chunk with no
// choices, then [DONE]. Text that is not a completion is returned unchanged.
func Streamed(whole string) string {
	var cr aihelper.ChatResponse
	if err := json.Unmarshal([]byte(whole), &cr); err != nil || len(cr.Choices) == 0 {
		return whole
	}
	type call struct {
		Index int `json:"index"`
		aihelper.ToolCall
	}
	type delta struct {
		Role      string `json:"role,omitempty"`
		Content   string `json:"content,omitempty"`
		ToolCalls []call `json:"tool_calls,omitempty"`
	}
	type choice struct {
		Delta        delta   `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	}
	frame := func(v any) string { raw, _ := json.Marshal(v); return "data: " + string(raw) + "\n\n" }
	c := cr.Choices[0]
	d := delta{Role: "assistant", Content: c.Message.Content}
	for i, tc := range c.Message.ToolCalls {
		d.ToolCalls = append(d.ToolCalls, call{Index: i, ToolCall: tc})
	}
	finish := c.FinishReason
	var b strings.Builder
	b.WriteString(frame(map[string]any{"choices": []choice{{Delta: d}}}))
	b.WriteString(frame(map[string]any{"choices": []choice{{FinishReason: &finish}}}))
	b.WriteString(frame(map[string]any{"choices": []choice{}, "usage": cr.Usage}))
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}
