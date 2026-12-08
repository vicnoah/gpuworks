//go:build linux && dqlite

package app

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/hub"
	"gpuworks.ai/gpuworks/internal/server/serverconfig"
)

// listenerFunctionCluster is a three-member forward cluster. Each member also
// holds an agent relay, as a member with a hub does.
func listenerFunctionCluster(t *testing.T) *forwardCluster {
	t.Helper()
	return newForwardClusterWith(t, func(m *forwardMember) {
		m.forward.agents = &memberAgentRelay{forward: m.forward, relay: hub.NewAgentRelay(nil, nil, nil),
			remote: func(r *http.Request) string { return r.RemoteAddr }}
	}, 1, 2, 3)
}

// publicAddress serves m's public entry, composed by publicHandler as New
// composes a member that is not a generation, on an address that serves only
// fns, tagged the way connFunctions tags a socket that is not loopback.
func (m *forwardMember) publicAddress(t *testing.T, fns ...string) string {
	t.Helper()
	server := httptest.NewUnstartedServer(publicHandler(m.forward.local, m.forward.wrap, notServedAnswer(nil, slog.New(slog.DiscardHandler), ""), false))
	server.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, listenerFunctionsKey{}, fns)
	}
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}

// TestAListenerServesOnlyItsFunctionsOnEveryMember: whether a path is served
// on an address is decided by the member that accepted the connection,
// before it forwards or relays anything. A member that does not lead answers
// a path its address does not serve exactly as the leader does, and the
// leader never sees the request.
//
//	GPUWORKS_TEST_STRICT=1 GPUWORKS_DQLITE_BIN=<helper> go test -tags dqlite -run TestAListenerServesOnlyItsFunctionsOnEveryMember ./internal/server/app/
func TestAListenerServesOnlyItsFunctionsOnEveryMember(t *testing.T) {
	c := listenerFunctionCluster(t)
	c.lead(2)
	follower, leader := c.members[1], c.members[2]
	gatewayOnly := map[uint64]string{1: follower.publicAddress(t, serverconfig.FunctionGateway), 2: leader.publicAddress(t, serverconfig.FunctionGateway)}
	consoleOnly := map[uint64]string{1: follower.publicAddress(t, serverconfig.FunctionConsole), 2: leader.publicAddress(t, serverconfig.FunctionConsole)}

	for _, tc := range []struct {
		name  string
		addrs map[uint64]string
		path  string
	}{
		{name: "management API on a gateway-only address", addrs: gatewayOnly, path: "/api/v1/nodes"},
		{name: "gateway on a console-only address", addrs: consoleOnly, path: "/v1/models"},
		{name: "agent connect on a gateway-only address", addrs: gatewayOnly, path: agentConnectPath},
		{name: "agent connect on a console-only address", addrs: consoleOnly, path: agentConnectPath + "?lane=" + proto.LaneCtrl},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leaderStatus, leaderBody, _ := forwardGet(t, tc.addrs[2]+tc.path)
			if leaderStatus != http.StatusNotFound {
				t.Fatalf("leader answered %s with %d %q, want 404", tc.path, leaderStatus, leaderBody)
			}
			status, body, header := forwardGet(t, tc.addrs[1]+tc.path)
			if !accessLogRequestID.MatchString(header.Get("X-Request-ID")) {
				t.Fatalf("follower answered %s without the access log's request id", tc.path)
			}
			if status != leaderStatus || body != leaderBody {
				t.Fatalf("follower answered %s with %d %q (served by %q), want the leader's %d %q",
					tc.path, status, body, header.Get("X-Served-By"), leaderStatus, leaderBody)
			}
		})
	}

	// What an address does serve still reaches the leader from a follower.
	for _, tc := range []struct{ addr, path string }{
		{gatewayOnly[1], "/v1/models"},
		{consoleOnly[1], "/api/v1/nodes"},
	} {
		if status, body, header := forwardGet(t, tc.addr+tc.path); status != http.StatusOK || header.Get("X-Served-By") != "2" || !strings.HasPrefix(body, "member=2 ") {
			t.Fatalf("follower did not forward %s it serves: %d %q", tc.path, status, body)
		}
	}
}

// TestAJoinedMemberAnswersWhatItsAddressDoesNotServe drives a joined member's
// public chain as production builds it: the closed member's handler, with a
// business generation composed as New composes it installed behind the gate.
// Open or closed, a path the address does not serve gets the 404 an ordinary
// server gives, under the security headers and the access log, and reaches
// neither the member layer (which forwards and relays) nor the router.
//
//	GPUWORKS_TEST_STRICT=1 GPUWORKS_DQLITE_BIN=<helper> go test -tags dqlite -run TestAJoinedMemberAnswersWhatItsAddressDoesNotServe ./internal/server/app/
func TestAJoinedMemberAnswersWhatItsAddressDoesNotServe(t *testing.T) {
	var logged bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, nil))
	closed := newWaitingClosedMemberApp(&memberRuntime{member: closedMember{cfg: Config{DataDir: t.TempDir()}, log: log}}, nil)
	var reached atomic.Int64
	router := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached.Add(1); w.WriteHeader(http.StatusTeapot) })
	member := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Add(1); next.ServeHTTP(w, r) })
	}
	chain := businessChain(nil, log, t.TempDir(), router)
	refuse := notServedAnswer(nil, log, t.TempDir())
	generation := publicHandler(chain, member, refuse, true)

	// What an ordinary server answers on a gateway-only address.
	single := httptest.NewRecorder()
	want := httptest.NewRequest(http.MethodGet, "/api/v1/nodes", nil)
	publicHandler(chain, member, refuse, false).ServeHTTP(single, want.WithContext(context.WithValue(want.Context(), listenerFunctionsKey{}, []string{serverconfig.FunctionGateway})))
	if single.Code != http.StatusNotFound || reached.Load() != 0 {
		t.Fatalf("an ordinary server answered %d and reached the member layer or router %d times", single.Code, reached.Load())
	}

	for _, state := range []string{"closed", "open"} {
		t.Run(state, func(t *testing.T) {
			if state == "open" {
				// Open: a generation installed and nothing else holding
				// business closed.
				closed.businessHTTP.materialRequired.Store(false)
				t.Cleanup(func() { closed.businessHTTP.materialRequired.Store(true) })
				closed.businessHTTP.setBusinessHandler(withinGeneration(context.Background(), generation))
				t.Cleanup(func() { closed.businessHTTP.setBusinessHandler(nil) })
			}
			for _, tc := range []struct {
				path string
				fns  []string
			}{
				{"/api/v1/nodes", []string{serverconfig.FunctionGateway}},
				{ClusterUpgradeProgressPath, []string{serverconfig.FunctionGateway}},
				{"/v1/models", []string{serverconfig.FunctionConsole}},
				{agentConnectPath + "?lane=" + proto.LaneCtrl, []string{serverconfig.FunctionConsole, serverconfig.FunctionGateway}},
			} {
				logged.Reset()
				reached.Store(0)
				req := httptest.NewRequest(http.MethodGet, tc.path, nil)
				rec := httptest.NewRecorder()
				closed.http.Handler.ServeHTTP(rec, req.WithContext(context.WithValue(req.Context(), listenerFunctionsKey{}, tc.fns)))
				fresh := httptest.NewRecorder()
				notServedHere(fresh, req, serverconfig.FunctionOf(req.URL.Path))
				if rec.Code != http.StatusNotFound || rec.Body.String() != fresh.Body.String() {
					t.Fatalf("%s: %d %q, want 404 %q", tc.path, rec.Code, rec.Body.String(), fresh.Body.String())
				}
				if n := reached.Load(); n != 0 {
					t.Fatalf("%s reached the member layer or router %d times", tc.path, n)
				}
				id := rec.Header().Get("X-Request-ID")
				if !accessLogRequestID.MatchString(id) {
					t.Fatalf("%s: X-Request-ID = %q, want the access log's id", tc.path, id)
				}
				for _, header := range []string{"X-Content-Type-Options", "X-Frame-Options", "Content-Security-Policy", "Referrer-Policy"} {
					if got, ordinary := rec.Header().Get(header), single.Header().Get(header); got == "" || got != ordinary {
						t.Fatalf("%s: %s = %q, want the ordinary server's %q", tc.path, header, got, ordinary)
					}
				}
				line := logged.String()
				if !strings.Contains(line, `"msg":"http request"`) || !strings.Contains(line, `"request_id":"`+id+`"`) || !strings.Contains(line, `"status":404`) {
					t.Fatalf("%s: access log = %q, want one 404 line with request id %s", tc.path, line, id)
				}
			}
			// What the address serves passes the check: a closed gate
			// answers liveness on every address and refuses business; on
			// an open member both reach the member layer and the router.
			for _, path := range []string{"/healthz", "/v1/models"} {
				reached.Store(0)
				req := httptest.NewRequest(http.MethodGet, path, nil)
				rec := httptest.NewRecorder()
				closed.http.Handler.ServeHTTP(rec, req.WithContext(context.WithValue(req.Context(), listenerFunctionsKey{}, []string{serverconfig.FunctionGateway})))
				switch {
				case state == "closed" && path == "/healthz" && rec.Code != http.StatusOK:
					t.Fatalf("closed member's liveness on a gateway-only address = %d", rec.Code)
				case state == "closed" && path == "/healthz":
				case state == "closed" && rec.Code != http.StatusServiceUnavailable:
					t.Fatalf("closed member's gateway on a gateway-only address = %d, want its 503 refusal", rec.Code)
				case state == "open" && (rec.Code != http.StatusTeapot || reached.Load() != 2):
					t.Fatalf("open member's %s on a gateway-only address = %d, reached %d", path, rec.Code, reached.Load())
				}
			}
		})
	}
}
