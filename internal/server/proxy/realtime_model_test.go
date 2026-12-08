package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"gpuworks.ai/gpuworks/internal/proto"
	fakehandler "gpuworks.ai/gpuworks/test/fake-engine/handler"
)

// A client of a deployment whose engine answers under another name than the
// public one (here the engine serves the model mount, as an unaliased
// launch does) opens /v1/realtime with the public name and names it again in
// session.update, as vLLM's realtime protocol asks. The engine, the fake
// engine with vLLM's realtime events and its permessage-deflate acceptance,
// sees its own name in both and transcribes. The client offers compression,
// as every browser does, and sends an event long enough to be compressed.
//
// go test ./internal/server/proxy -run '^TestRealtimeSessionUpdateReachesTheEngineUnderItsName$'
func TestRealtimeSessionUpdateReachesTheEngineUnderItsName(t *testing.T) {
	engine := fakehandler.New(fakehandler.Options{Model: "/runtime/model", ResponseText: "hello there", PromptTokens: 3, CompletionTokens: 2})
	p, key, closeUpstream := newProxyE2E(t, engine)
	defer closeUpstream()
	desired, _ := json.Marshal(proto.InstanceDesiredState{ResolvedLaunch: proto.ResolvedLaunch{Entrypoint: []string{"vllm", "serve", "/runtime/model"}, ModelMount: "/runtime/model"}})
	if err := storeOf(p.store).UpdateInstanceDesiredState("omni-instance", string(desired)); err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(p.Handler())
	defer front.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+"/v1/realtime?model=omni", &websocket.DialOptions{
		HTTPHeader:      http.Header{"Authorization": []string{"Bearer " + key}},
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("handshake status=%d: %v", status, err)
	}
	defer conn.CloseNow()
	if got := response.Header.Get("Sec-WebSocket-Extensions"); got != "" {
		t.Fatalf("engine agreed to %q: the frames it reads would be compressed past the rename", got)
	}
	read := func() map[string]any {
		t.Helper()
		var event map[string]any
		if err := wsjson.Read(ctx, conn, &event); err != nil {
			t.Fatalf("read: %v", err)
		}
		return event
	}
	if event := read(); event["type"] != "session.created" {
		t.Fatalf("first event = %v", event)
	}
	session := map[string]any{"input_audio_format": "pcm16", "instructions": strings.Repeat("transcribe what is said. ", 8)}
	if err := wsjson.Write(ctx, conn, map[string]any{"type": "session.update", "model": "omni", "session": session}); err != nil {
		t.Fatal(err)
	}
	if event := read(); event["type"] != "session.updated" {
		t.Fatalf("session.update answered %v", event)
	}
	audio := base64.StdEncoding.EncodeToString(make([]byte, 3200))
	for _, event := range []map[string]any{
		{"type": "input_audio_buffer.append", "audio": audio},
		{"type": "input_audio_buffer.commit", "final": true},
	} {
		if err := wsjson.Write(ctx, conn, event); err != nil {
			t.Fatal(err)
		}
	}
	for {
		event := read()
		if event["type"] == "error" {
			t.Fatalf("engine error: %v", event)
		}
		if event["type"] == "transcription.done" {
			break
		}
	}
	// A session.update naming another model than the one routed by reaches
	// the engine as it was sent, and the engine says it does not serve it.
	if err := wsjson.Write(ctx, conn, map[string]any{"type": "session.update", "model": "another"}); err != nil {
		t.Fatal(err)
	}
	if event := read(); event["type"] != "error" || event["code"] != "model_not_found" || !strings.Contains(event["error"].(string), "`another`") {
		t.Fatalf("session.update for another model answered %v", event)
	}
}

// clientFrame is a masked frame as a client sends it.
func clientFrame(fin bool, opcode byte, payload []byte) []byte {
	h := frameHeader{fin: fin, masked: true, maskKey: [4]byte{0x37, 0xfa, 0x21, 0x3d}}
	frame := h.encode(payload)
	frame[0] = opcode
	if fin {
		frame[0] |= 0x80
	}
	return frame
}

// decodeFrames reads masked frames back into (opcode, fin, payload).
func decodeFrames(t *testing.T, b []byte) (frames []struct {
	opcode  byte
	fin     bool
	payload string
}) {
	t.Helper()
	for len(b) > 0 {
		h, ok := parseFrameHeader(b)
		if !ok || len(b) < h.size+int(h.length) {
			t.Fatalf("truncated frame in %q", b)
		}
		frames = append(frames, struct {
			opcode  byte
			fin     bool
			payload string
		}{h.opcode, h.fin, string(h.unmask(b[h.size : h.size+int(h.length)]))})
		b = b[h.size+int(h.length):]
	}
	return frames
}

// The client's frames reach the engine as they were sent, except the model
// of a whole session.update naming the public name, however the bytes are
// split across writes.
func TestRealtimeFramesRenameOnlyTheSessionUpdateModel(t *testing.T) {
	update := `{"type":"session.update","session":{"model":"keep"},"model":"omni"}`
	long := `{"type":"session.update","model":"omni","pad":"` + strings.Repeat("x", 300) + `"}`
	audio := bytes.Repeat([]byte{7}, realtimeEventLimit+10)
	var stream []byte
	for _, frame := range [][]byte{
		clientFrame(true, opText, []byte(update)),
		clientFrame(true, opText, []byte(`{"type":"session.update","model":"another"}`)),
		clientFrame(true, opText, []byte(`{"type":"input_audio_buffer.commit","model":"omni"}`)),
		clientFrame(true, 0x2, audio),
		clientFrame(false, opText, []byte(`{"type":"session.update",`)),
		clientFrame(true, 0x9, []byte("ping")),
		clientFrame(true, 0x0, []byte(`"model":"omni"}`)),
		clientFrame(true, opText, []byte(long)),
	} {
		stream = append(stream, frame...)
	}
	want := []string{
		`{"type":"session.update","session":{"model":"keep"},"model":"/runtime/model"}`,
		`{"type":"session.update","model":"another"}`,
		`{"type":"input_audio_buffer.commit","model":"omni"}`,
		string(audio),
		`{"type":"session.update",`,
		"ping",
		`"model":"omni"}`,
		strings.Replace(long, `"model":"omni"`, `"model":"/runtime/model"`, 1),
	}
	for _, chunk := range []int{1, 3, 7, 4096, len(stream)} {
		var out bytes.Buffer
		conn := &realtimeModelConn{ReadWriteCloser: nopReadWriteCloser{&out}, rename: realtimeRename{public: "omni", engine: []byte(`"/runtime/model"`)}}
		for i := 0; i < len(stream); i += chunk {
			part := stream[i:min(i+chunk, len(stream))]
			if n, err := conn.Write(part); err != nil || n != len(part) {
				t.Fatalf("chunk %d: write = %d, %v", chunk, n, err)
			}
		}
		frames := decodeFrames(t, out.Bytes())
		if len(frames) != len(want) {
			t.Fatalf("chunk %d: %d frames, want %d", chunk, len(frames), len(want))
		}
		for i, frame := range frames {
			if frame.payload != want[i] {
				t.Fatalf("chunk %d: frame %d = %.80q, want %.80q", chunk, i, frame.payload, want[i])
			}
		}
		if frames[4].fin || frames[4].opcode != opText || frames[6].opcode != 0x0 || !frames[6].fin {
			t.Fatalf("chunk %d: fragmentation changed: %+v", chunk, frames[4:7])
		}
	}
}

// A failed write to the engine is the client's write error.
func TestRealtimeFramesReportAFailedWrite(t *testing.T) {
	conn := &realtimeModelConn{ReadWriteCloser: nopReadWriteCloser{failingWriter{}}, rename: realtimeRename{public: "omni", engine: []byte(`"/m"`)}}
	if _, err := conn.Write(clientFrame(true, opText, []byte(`{"type":"session.update","model":"omni"}`))); !errors.Is(err, errEngineGone) {
		t.Fatalf("err = %v", err)
	}
}

var errEngineGone = errors.New("engine connection closed")

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errEngineGone }

type nopReadWriteCloser struct {
	w interface{ Write([]byte) (int, error) }
}

func (n nopReadWriteCloser) Read([]byte) (int, error)    { return 0, errEngineGone }
func (n nopReadWriteCloser) Write(p []byte) (int, error) { return n.w.Write(p) }
func (n nopReadWriteCloser) Close() error                { return nil }

// A deployment whose engine answers under the public name needs no rename,
// so the gateway leaves the handshake alone and the client keeps the
// compression the engine agrees to.
//
// go test ./internal/server/proxy -run '^TestRealtimeUnderThePublicNameKeepsCompression$'
func TestRealtimeUnderThePublicNameKeepsCompression(t *testing.T) {
	engine := fakehandler.New(fakehandler.Options{Model: "omni", ResponseText: "hello there", PromptTokens: 3, CompletionTokens: 2})
	p, key, closeUpstream := newProxyE2E(t, engine)
	defer closeUpstream()
	front := httptest.NewServer(p.Handler())
	defer front.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+"/v1/realtime?model=omni", &websocket.DialOptions{
		HTTPHeader:      http.Header{"Authorization": []string{"Bearer " + key}},
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	defer conn.CloseNow()
	if got := response.Header.Get("Sec-WebSocket-Extensions"); !strings.Contains(got, "permessage-deflate") {
		t.Fatalf("Sec-WebSocket-Extensions = %q, want the engine's permessage-deflate", got)
	}
	var event map[string]any
	if err := wsjson.Read(ctx, conn, &event); err != nil || event["type"] != "session.created" {
		t.Fatalf("first event = %v, %v", event, err)
	}
	if err := wsjson.Write(ctx, conn, map[string]any{"type": "session.update", "model": "omni", "session": map[string]any{"instructions": strings.Repeat("transcribe what is said. ", 8)}}); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Read(ctx, conn, &event); err != nil || event["type"] != "session.updated" {
		t.Fatalf("session.update answered %v, %v", event, err)
	}
}
