package handler

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// pcm16 is n samples of 16-bit PCM, base64 encoded as the realtime protocol
// carries audio.
func pcm16(samples int) string { return base64.StdEncoding.EncodeToString(make([]byte, 2*samples)) }

func dialRealtime(t *testing.T, opts Options) (*websocket.Conn, context.Context) {
	t.Helper()
	server := httptest.NewServer(New(opts))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	conn, response, err := websocket.Dial(ctx, server.URL+"/v1/realtime", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status=%d", response.StatusCode)
	}
	created := readEvent(t, ctx, conn)
	if created["type"] != "session.created" || !strings.HasPrefix(created["id"].(string), "sess-") || created["created"] == nil {
		t.Fatalf("first event=%v, want vLLM's session.created {id, created}", created)
	}
	return conn, ctx
}

func readEvent(t *testing.T, ctx context.Context, conn *websocket.Conn) map[string]any {
	t.Helper()
	var event map[string]any
	if err := wsjson.Read(ctx, conn, &event); err != nil {
		t.Fatal(err)
	}
	return event
}

func sendEvent(t *testing.T, ctx context.Context, conn *websocket.Conn, event map[string]any) {
	t.Helper()
	if err := wsjson.Write(ctx, conn, event); err != nil {
		t.Fatal(err)
	}
}

func wantError(t *testing.T, event map[string]any, code string) {
	t.Helper()
	if event["type"] != "error" || event["code"] != code {
		t.Fatalf("event=%v, want error with code %q", event, code)
	}
	if _, ok := event["error"].(string); !ok {
		t.Fatalf("event=%v: vLLM's error event carries the message as a string", event)
	}
}

// A transcription as the console and the soak's realtime line drive it: the
// session names the served model, a commit starts the transcription, each
// appended chunk is answered with a delta, and the final commit ends it with
// the whole text and usage. A second utterance on the same socket works the
// same way.
func TestRealtimeTranscriptionStreamsDeltasAndEndsOnTheFinalCommit(t *testing.T) {
	conn, ctx := dialRealtime(t, Options{Model: "voxtral", ResponseText: "hello realtime world", PromptTokens: 12, CompletionTokens: 3})
	sendEvent(t, ctx, conn, map[string]any{"type": "session.update", "model": "voxtral", "session": map[string]any{"modalities": []string{"text"}}})
	if updated := readEvent(t, ctx, conn); updated["type"] != "session.updated" || updated["session"].(map[string]any)["modalities"] == nil {
		t.Fatalf("event=%v", updated)
	}
	for round := 0; round < 2; round++ {
		sendEvent(t, ctx, conn, map[string]any{"type": "input_audio_buffer.commit"})
		var deltas []string
		for i := 0; i < 3; i++ {
			sendEvent(t, ctx, conn, map[string]any{"type": "input_audio_buffer.append", "audio": pcm16(1600)})
			event := readEvent(t, ctx, conn)
			if event["type"] != "transcription.delta" {
				t.Fatalf("round %d chunk %d: event=%v", round, i, event)
			}
			deltas = append(deltas, event["delta"].(string))
		}
		sendEvent(t, ctx, conn, map[string]any{"type": "input_audio_buffer.commit", "final": true})
		done := readEvent(t, ctx, conn)
		usage, _ := done["usage"].(map[string]any)
		if done["type"] != "transcription.done" || done["text"] != "hello realtime world" || done["text"] != strings.Join(deltas, "") ||
			usage["prompt_tokens"] != float64(12) || usage["completion_tokens"] != float64(3) || usage["total_tokens"] != float64(15) {
			t.Fatalf("round %d: done=%v deltas=%q", round, done, deltas)
		}
	}
}

// Audio sent before the transcription starts is consumed when it starts, and a
// final commit with nothing running still answers (the catalog's Voxtral patch;
// pristine upstream drops it).
func TestRealtimeFinalCommitTranscribesBufferedAudio(t *testing.T) {
	conn, ctx := dialRealtime(t, Options{Model: "voxtral", ResponseText: "one two"})
	sendEvent(t, ctx, conn, map[string]any{"type": "session.update", "model": "voxtral"})
	readEvent(t, ctx, conn)
	for i := 0; i < 2; i++ {
		sendEvent(t, ctx, conn, map[string]any{"type": "input_audio_buffer.append", "audio": pcm16(160)})
	}
	sendEvent(t, ctx, conn, map[string]any{"type": "input_audio_buffer.commit", "final": true})
	for _, want := range []string{"one", " two"} {
		if event := readEvent(t, ctx, conn); event["type"] != "transcription.delta" || event["delta"] != want {
			t.Fatalf("event=%v, want delta %q", event, want)
		}
	}
	if done := readEvent(t, ctx, conn); done["type"] != "transcription.done" || done["text"] != "one two" {
		t.Fatalf("done=%v", done)
	}
}

// Each refusal is an error event in vLLM's shape and leaves the socket usable.
func TestRealtimeRefusalsAreErrorEvents(t *testing.T) {
	conn, ctx := dialRealtime(t, Options{Model: "voxtral"})
	sendEvent(t, ctx, conn, map[string]any{"type": "input_audio_buffer.commit"})
	wantError(t, readEvent(t, ctx, conn), "model_not_validated")
	sendEvent(t, ctx, conn, map[string]any{"type": "session.update", "session": map[string]any{}})
	wantError(t, readEvent(t, ctx, conn), "invalid_event")
	sendEvent(t, ctx, conn, map[string]any{"type": "session.update", "model": "someone-else"})
	wantError(t, readEvent(t, ctx, conn), "model_not_found")
	sendEvent(t, ctx, conn, map[string]any{"type": "response.create"})
	wantError(t, readEvent(t, ctx, conn), "unknown_event")
	for _, audio := range []any{"", "not base64!", base64.StdEncoding.EncodeToString([]byte{1}), base64.StdEncoding.EncodeToString([]byte{1, 2, 3})} {
		sendEvent(t, ctx, conn, map[string]any{"type": "input_audio_buffer.append", "audio": audio})
		wantError(t, readEvent(t, ctx, conn), "invalid_audio")
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	wantError(t, readEvent(t, ctx, conn), "invalid_json")
	// Still serving after every refusal.
	sendEvent(t, ctx, conn, map[string]any{"type": "session.update", "model": "voxtral"})
	if event := readEvent(t, ctx, conn); event["type"] != "session.updated" {
		t.Fatalf("event=%v", event)
	}
}

// A handler serving several instances' models (a shared test port) accepts
// each of them, and an empty name means the served model, as vLLM's
// _is_model_supported does.
func TestRealtimeSessionAcceptsEveryServedModel(t *testing.T) {
	conn, ctx := dialRealtime(t, Options{Model: "first", Models: func() []string { return []string{"first", "second"} }})
	for _, model := range []string{"second", "first", ""} {
		sendEvent(t, ctx, conn, map[string]any{"type": "session.update", "model": model})
		if event := readEvent(t, ctx, conn); event["type"] != "session.updated" {
			t.Fatalf("model %q: event=%v", model, event)
		}
	}
	sendEvent(t, ctx, conn, map[string]any{"type": "session.update", "model": "third"})
	wantError(t, readEvent(t, ctx, conn), "model_not_found")
}

func TestRealtimeRefusesPlainHTTPAndWaitsWhileAsleep(t *testing.T) {
	handler := New(Options{Model: "voxtral"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/realtime", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d", response.Code)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	sleep, err := http.Post(server.URL+"/sleep?level=1", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = sleep.Body.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if conn, _, err := websocket.Dial(ctx, server.URL+"/v1/realtime", nil); err == nil {
		_ = conn.CloseNow()
		t.Fatal("a sleeping engine accepted a realtime session")
	}
	wake, err := http.Post(server.URL+"/wake_up", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = wake.Body.Close()
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL+"/v1/realtime", nil)
	if err != nil {
		t.Fatalf("after wake: %v", err)
	}
	defer conn.CloseNow()
	if event := readEvent(t, ctx, conn); event["type"] != "session.created" {
		t.Fatalf("event=%v", event)
	}
}
