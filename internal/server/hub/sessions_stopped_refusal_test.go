package hub

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	agentconn "gpuworks.ai/gpuworks/internal/agent/conn"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// A hub that stopped taking sessions (its process or business generation is
// stopping) refuses an agent's connect with a 503 that says when to come
// back, on its own sessions and on a member's relay, and the agent's own
// connection code reads it as such: it reconnects after the Retry-After,
// not after its backoff.
func TestStoppedHubRefusalSaysWhenToComeBack(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "hub_sessions_stopped_refusal"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := New(st, slog.Default())
	h.StopSessions()
	relay := NewAgentRelay(slog.Default(), func(context.Context, string, string, string) (net.Conn, uint64, bool, error) {
		return nil, 0, false, nil
	}, func() (uint64, bool) { return 0, false })
	relay.Close()
	for name, handler := range map[string]http.HandlerFunc{
		"hub":   h.ServeWS,
		"relay": func(w http.ResponseWriter, r *http.Request) { relay.ServeWS(w, r, r.RemoteAddr) },
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(handler)
			t.Cleanup(srv.Close)
			resp, err := http.Get(srv.URL + "/api/v1/agent/connect?lane=ctrl")
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "2" ||
				resp.Header.Get(proto.RefusalHeader) != proto.RefusalStopping || resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("answered %d, Retry-After %q, refusal %q, Cache-Control %q", resp.StatusCode,
					resp.Header.Get("Retry-After"), resp.Header.Get(proto.RefusalHeader), resp.Header.Get("Cache-Control"))
			}
			c := agentconn.New(agentconn.Credentials{ServerURL: srv.URL, NodeToken: "token"}, nil, noopHandlers{}, emptyProber{}, slog.Default())
			runErr := c.Run(t.Context())
			d, ok := agentconn.RetryLaterDelay(runErr)
			if !ok || d < 2*time.Second || d > 3*time.Second {
				t.Fatalf("the agent waits %v (server asked: %v) after %v, want 2-3s", d, ok, runErr)
			}
		})
	}
}
