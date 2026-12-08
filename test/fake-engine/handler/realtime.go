package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// realtimeHandler serves GET /v1/realtime with the event protocol of vLLM's
// realtime transcription connection (entrypoints/speech_to_text/realtime/
// connection.py; verbatim upstream copies are kept under
// internal/server/inferencecatalog/seed/testdata/voxtral-realtime):
//
//   - the server opens with session.created;
//   - session.update names the model at the top level; a missing or unknown
//     model is an error event (invalid_event, model_not_found);
//   - input_audio_buffer.append carries base64 PCM16; empty or undecodable
//     audio is an error event (invalid_audio);
//   - input_audio_buffer.commit before a validated session.update is an error
//     event (model_not_validated); a commit starts a transcription, a commit
//     with final=true ends its audio; while it runs, each appended chunk is
//     answered with one transcription.delta and the end with transcription.done
//     carrying the text and usage;
//   - any other event type is an error event (unknown_event), malformed JSON is
//     invalid_json; error events are {"type":"error","error":msg,"code":code}.
//
// Two deliberate differences from pristine upstream, both what the product
// actually serves or shows: a final commit with no transcription running
// starts one over the buffered audio and finishes it (the catalog's Voxtral
// pre-start patch fixes upstream's silent drop), and a valid session.update is
// acknowledged with session.updated carrying the event's session (the
// console's realtime log and its acceptance test read it; upstream sends
// nothing). Text and usage are this fixture's configured synthetic values.
func realtimeHandler(opts Options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireMethod(w, r, http.MethodGet) {
			return
		}
		// vLLM's server (uvicorn, ws_per_message_deflate on by default)
		// accepts a client's permessage-deflate offer.
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
		if err != nil {
			return
		}
		// This handler owns the socket; a disconnected peer has no close result to consume.
		defer func() { _ = conn.CloseNow() }()
		session := &realtimeSession{opts: opts, conn: conn, ctx: r.Context(), words: strings.Fields(opts.ResponseText)}
		if len(session.words) == 0 {
			session.words = []string{"fake"}
		}
		if err := session.send(map[string]any{"type": "session.created", "id": fmt.Sprintf("sess-%x", time.Now().UnixNano()), "created": time.Now().Unix()}); err != nil {
			return
		}
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var event map[string]any
			if err := json.Unmarshal(data, &event); err != nil {
				if session.fail("Invalid JSON", "invalid_json") != nil {
					return
				}
				continue
			}
			if err := session.handle(event); err != nil {
				return
			}
		}
	}
}

type realtimeSession struct {
	opts      Options
	conn      *websocket.Conn
	ctx       context.Context
	words     []string
	validated bool
	// generating is true between the commit that starts a transcription and
	// the final commit that ends it; buffered is the audio appended while none
	// runs, which the next transcription consumes first.
	generating bool
	buffered   int
	deltas     []string
}

func (s *realtimeSession) send(event any) error { return wsjson.Write(s.ctx, s.conn, event) }

func (s *realtimeSession) fail(message, code string) error {
	return s.send(map[string]any{"type": "error", "error": message, "code": code})
}

// handle answers one client event; a returned error is a write failure that
// ends the connection.
func (s *realtimeSession) handle(event map[string]any) error {
	switch event["type"] {
	case "session.update":
		model, ok := event["model"].(string)
		if !ok {
			return s.fail("Missing required field: model", "invalid_event")
		}
		if !s.opts.serves(model) {
			return s.fail(fmt.Sprintf("The model `%s` does not exist.", model), "model_not_found")
		}
		s.validated = true
		return s.send(map[string]any{"type": "session.updated", "session": event["session"]})
	case "input_audio_buffer.append":
		audio, _ := event["audio"].(string)
		decoded, err := base64.StdEncoding.DecodeString(audio)
		// PCM16: np.frombuffer(..., int16) refuses an odd byte count, and
		// empty audio is refused as well.
		if err != nil || len(decoded) == 0 || len(decoded)%2 != 0 {
			return s.fail("Invalid audio data", "invalid_audio")
		}
		if !s.generating {
			s.buffered++
			return nil
		}
		return s.delta()
	case "input_audio_buffer.commit":
		if !s.validated {
			return s.fail("Model not validated. Make sure to validate the model by sending a session.update event.", "model_not_validated")
		}
		final, _ := event["final"].(bool)
		if !s.generating {
			s.generating = true
			for ; s.buffered > 0; s.buffered-- {
				if err := s.delta(); err != nil {
					return err
				}
			}
		}
		if !final {
			return nil
		}
		text := strings.Join(s.deltas, "")
		s.generating, s.deltas = false, nil
		return s.send(map[string]any{"type": "transcription.done", "text": text, "usage": map[string]any{
			"prompt_tokens": s.opts.PromptTokens, "completion_tokens": s.opts.CompletionTokens, "total_tokens": s.opts.PromptTokens + s.opts.CompletionTokens,
		}})
	default:
		return s.fail(fmt.Sprintf("Unknown event type: %v", event["type"]), "unknown_event")
	}
}

// delta answers one consumed audio chunk with the next word of the
// configured text.
func (s *realtimeSession) delta() error {
	word := s.words[len(s.deltas)%len(s.words)]
	if len(s.deltas) > 0 {
		word = " " + word
	}
	s.deltas = append(s.deltas, word)
	return s.send(map[string]any{"type": "transcription.delta", "delta": word})
}
