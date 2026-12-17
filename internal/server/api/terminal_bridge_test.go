package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/server/webterm"
)

// bridgeSessions is the store as the terminal manager sees it, recording how
// each session was closed.
type bridgeSessions struct {
	mu     sync.Mutex
	closed []string
}

func (*bridgeSessions) TerminalSettings() store.TerminalSettings {
	return store.TerminalSettings{Enabled: true, IdleTimeoutMin: 15, MaxPerNode: 4, MaxGlobal: 8}
}

func (*bridgeSessions) CreateTerminalSession(s *store.TerminalSession) (*store.TerminalSession, error) {
	s.ID = 1
	return s, nil
}

func (b *bridgeSessions) CloseTerminalSession(_ uint, _, _ int64, reason string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = append(b.closed, reason)
	return nil
}

// bridge runs the terminal handler's bridgeTerminal between a browser
// WebSocket and an agent stream (a net.Pipe, as a yamux stream looks), then
// closes the stream and the socket the way the handler does, and returns the
// bridge's close reason and every message the browser received. agent plays
// the node's side; access answers the revocation check.
func bridge(t *testing.T, mgr *webterm.Manager, access func() streamAccess, agent func(stream net.Conn)) (string, []websocket.MessageType, [][]byte) {
	t.Helper()
	sess, err := mgr.Begin(webterm.Request{UserID: 1, NodeUUID: "node-1", Target: "host"})
	if err != nil {
		t.Fatal(err)
	}
	reason := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		serverSide, agentSide := net.Pipe()
		go agent(agentSide)
		got := bridgeTerminal(r.Context(), c, serverSide, sess, access, nil)
		_ = serverSide.Close()
		_ = sess.Close(got)
		reason <- got
		_ = c.Close(websocket.StatusNormalClosure, "session ended")
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	var types []websocket.MessageType
	var payloads [][]byte
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			break
		}
		types = append(types, typ)
		payloads = append(payloads, data)
	}
	return <-reason, types, payloads
}

func always() streamAccess  { return streamAllowed }
func refused() streamAccess { return streamRefused }

// holdOpen plays an agent whose shell stays up: the stream ends only when the
// server closes it.
func holdOpen(stream net.Conn) {
	_, _ = io.Copy(io.Discard, stream)
	_ = stream.Close()
}

func exitMessages(t *testing.T, payloads [][]byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, p := range payloads {
		var msg map[string]any
		if json.Unmarshal(p, &msg) == nil && msg["type"] == "exit" {
			out = append(out, msg)
		}
	}
	return out
}

// A stream from the agent that ends without the shell's exit was cut under the
// shell: the browser is told so with a coded cause it localizes (GWKS-769),
// and the audit records the node as gone.
func TestTerminalAgentStreamCutSendsTheCause(t *testing.T) {
	reason, types, payloads := bridge(t, webterm.New(&bridgeSessions{}), always, func(stream net.Conn) {
		_ = proto.WriteTermFrame(stream, proto.TermData, []byte("$ "))
		_ = stream.Close()
	})
	if reason != webterm.ReasonNodeGone {
		t.Fatalf("close reason = %q, want %q", reason, webterm.ReasonNodeGone)
	}
	if len(payloads) != 2 || types[0] != websocket.MessageBinary || string(payloads[0]) != "$ " || types[1] != websocket.MessageText {
		t.Fatalf("browser got %v %q", types, payloads)
	}
	want := `{"type":"exit","code":-1,"cause":{"code":"TERMINAL_AGENT_DISCONNECTED","message":"the connection to the node was interrupted, so the terminal session ended; reconnecting opens a new shell"}}`
	if string(payloads[1]) != want {
		t.Fatalf("exit message = %s\nwant %s", payloads[1], want)
	}
}

// The shell's own exit is passed on as it was, with no cause: nothing was cut.
func TestTerminalShellExitCarriesNoCause(t *testing.T) {
	reason, _, payloads := bridge(t, webterm.New(&bridgeSessions{}), always, func(stream net.Conn) {
		_ = proto.WriteTermFrame(stream, proto.TermExit, proto.EncodeExit(0, ""))
		_ = stream.Close()
	})
	if reason != webterm.ReasonShellExited {
		t.Fatalf("close reason = %q, want %q", reason, webterm.ReasonShellExited)
	}
	if len(payloads) != 1 {
		t.Fatalf("browser got %q", payloads)
	}
	var msg map[string]any
	if err := json.Unmarshal(payloads[0], &msg); err != nil {
		t.Fatal(err)
	}
	if msg["type"] != "exit" || msg["code"] != float64(0) || msg["cause"] != nil {
		t.Fatalf("exit message = %s", payloads[0])
	}
}

// A session the server ends itself (idle timeout, revocation) closes the
// agent stream after the bridge returned: the browser gets the server's own
// exit and never the cut cause (the agent pump sees that stream end too).
// Repeated because the pump and the close race.
func TestTerminalServerEndedSessionsGiveNoCutCause(t *testing.T) {
	for i := 0; i < 20; i++ {
		reason, _, payloads := bridge(t, webterm.New(&bridgeSessions{}, webterm.WithIdleTimeout(50*time.Millisecond)), always, holdOpen)
		exits := exitMessages(t, payloads)
		if reason != webterm.ReasonIdleTimeout || len(exits) != 1 || exits[0]["reason"] != "idle timeout" || exits[0]["cause"] != nil {
			t.Fatalf("idle run %d: reason %q, exits %v", i, reason, exits)
		}
	}
	for i := 0; i < 20; i++ {
		reason, _, payloads := bridge(t, webterm.New(&bridgeSessions{}), refused, holdOpen)
		exits := exitMessages(t, payloads)
		if reason != webterm.ReasonClientClosed || len(exits) != 1 {
			t.Fatalf("revoked run %d: reason %q, exits %v", i, reason, exits)
		}
		if cause, _ := exits[0]["cause"].(map[string]any); cause["code"] != ErrorTerminalAccessEnded {
			t.Fatalf("revoked run %d: exit %v", i, exits[0])
		}
	}
}

// A revoked caller is told the session ended because it may no longer open the
// terminal, not that a connection was lost: Reconnect would not mend it.
func TestTerminalRevocationSendsTheAccessCause(t *testing.T) {
	reason, types, payloads := bridge(t, webterm.New(&bridgeSessions{}), refused, holdOpen)
	if reason != webterm.ReasonClientClosed {
		t.Fatalf("close reason = %q, want %q", reason, webterm.ReasonClientClosed)
	}
	if len(payloads) != 1 || types[0] != websocket.MessageText {
		t.Fatalf("browser got %v %q", types, payloads)
	}
	want := `{"type":"exit","code":-1,"cause":{"code":"TERMINAL_ACCESS_ENDED","message":"your sign-in or permission no longer allows this terminal, so the session ended; sign in again or ask an administrator for terminal access"}}`
	if string(payloads[0]) != want {
		t.Fatalf("exit message = %s\nwant %s", payloads[0], want)
	}
}

// A re-check the store could not answer is not a refusal: the session ends as
// before, but says so, with Reconnect as the fix once the service answers.
func TestTerminalUncheckedAccessSaysSoNotRevoked(t *testing.T) {
	reason, _, payloads := bridge(t, webterm.New(&bridgeSessions{}), func() streamAccess { return streamUnchecked }, holdOpen)
	if reason != webterm.ReasonClientClosed {
		t.Fatalf("close reason = %q, want %q", reason, webterm.ReasonClientClosed)
	}
	want := `{"type":"exit","code":-1,"cause":{"code":"TERMINAL_ACCESS_UNCHECKED","message":"the server could not confirm your access to this terminal, so the session ended; reconnect once the service answers again"}}`
	if len(payloads) != 1 || string(payloads[0]) != want {
		t.Fatalf("browser got %q\nwant %s", payloads, want)
	}
}

// A revoked caller whose browser stopped reading while the shell floods
// output must still lose the shell at once: telling the browser why may not
// wait behind the agent pump stuck on that browser.
func TestTerminalRevocationEndsTheSessionWhileTheBrowserStalls(t *testing.T) {
	sess, err := webterm.New(&bridgeSessions{}).Begin(webterm.Request{UserID: 1, NodeUUID: "node-1", Target: "host"})
	if err != nil {
		t.Fatal(err)
	}
	var written, lastWrite atomic.Int64
	flood := func(stream net.Conn) {
		chunk := []byte(strings.Repeat("x", 32<<10))
		for {
			if err := proto.WriteTermFrame(stream, proto.TermData, chunk); err != nil {
				return
			}
			written.Add(int64(len(chunk)))
			lastWrite.Store(time.Now().UnixNano())
		}
	}
	// Allowed until the flood has stalled (the browser's socket is full and
	// the agent pump blocked on it), then revoked.
	access := func() streamAccess {
		if written.Load() > 0 && time.Since(time.Unix(0, lastWrite.Load())) > 300*time.Millisecond {
			return streamRefused
		}
		return streamAllowed
	}
	reason := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		serverSide, agentSide := net.Pipe()
		go flood(agentSide)
		got := bridgeTerminal(r.Context(), c, serverSide, sess, access, nil)
		_ = serverSide.Close()
		_ = sess.Close(got)
		reason <- got
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow() // never read: the browser stalls
	select {
	case got := <-reason:
		if got != webterm.ReasonClientClosed {
			t.Fatalf("close reason = %q, want %q", got, webterm.ReasonClientClosed)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("the bridge did not end the revoked session while the browser stalled (%d bytes flooded)", written.Load())
	}
}

// An agent whose pty took no more input ends the session with an exit frame
// that says so (proto.TermExitInputFailed). The browser is told the shell's
// side ended the session, as a coded cause, not that the connection to the
// node was cut, and the audit records the input failure (GWKS-798).
func TestTerminalInputFailureIsNotAnAgentDisconnect(t *testing.T) {
	reason, _, payloads := bridge(t, webterm.New(&bridgeSessions{}), always, func(stream net.Conn) {
		_ = proto.WriteTermFrame(stream, proto.TermExit, proto.EncodeExit(-1, proto.TermExitInputFailed))
		_ = stream.Close()
	})
	if reason != "input_failed" {
		t.Fatalf("audited close reason = %q, want input_failed", reason)
	}
	if len(payloads) != 1 {
		t.Fatalf("browser got %q", payloads)
	}
	want := `{"type":"exit","code":-1,"cause":{"code":"TERMINAL_INPUT_FAILED","message":"the shell on the node stopped taking input, so the terminal session ended; reconnecting opens a new shell"}}`
	if string(payloads[0]) != want {
		t.Fatalf("exit message = %s\nwant %s", payloads[0], want)
	}
}
