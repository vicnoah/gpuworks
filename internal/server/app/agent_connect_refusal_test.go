//go:build linux && dqlite

package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// agentConnects are the agent's connects: the ctrl lane, the data lane, and
// an older agent's single lane.
var agentConnects = []string{agentConnectPath + "?lane=ctrl", agentConnectPath + "?lane=data", agentConnectPath}

// routedForward is a member that takes part in the member route, whose
// leader is member 2 at addr (or, with leader 0, unknown).
func routedForward(t *testing.T, leader uint64, addr string) *memberForward {
	t.Helper()
	f := newMemberForward(nil, newBusinessRefusals(), nil, nil, nil)
	f.id, f.server = 1, &http.Server{}
	f.peerTLS = func(context.Context, uint64, string) (*tls.Config, error) {
		return &tls.Config{MinVersion: tls.VersionTLS13}, nil
	}
	if addr != "" {
		f.routes[2] = addr
	}
	if leader != 0 {
		f.observed.Store(&memberLeaderObservation{leader: leader, at: time.Now()})
	}
	return f
}

// closedPort is an address nothing listens on.
func closedPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// Every 503 an agent's connect can get while the control plane starts, is
// closed, cannot reach its leader or stops says when to come back
// (Retry-After) and why (the refusal code): an agent then reconnects after
// the Retry-After instead of after a backoff that may have grown to 30 s.
// The cells of TestMemberOuterChainContract check the same through the
// whole chain; this covers each refusal on its own, the leader's end of the
// member route and the stop included.
func TestEveryAgentConnectRefusalSaysWhenToComeBack(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	stopped, stop := context.WithCancel(context.Background())
	stop()
	stopping, _ := trackRunRequests(stopped, ok)
	upgrading := newBusinessHandlerGate()
	upgrading.clusterUpgrade.Store(true)
	unreachable := routedForward(t, 2, closedPort(t))
	unreachable.reach.Store(&memberReach{leader: 2, down: true})
	leader := routedForward(t, 2, "")
	leader.local = ok

	cases := []struct {
		name       string
		handler    http.Handler
		tls        bool // the request arrives over the member route
		refusal    string
		retryAfter string
	}{
		{"starting: no business generation", newBusinessHandlerGate(), false, refusalNoGeneration, "2"},
		{"business closed for a cluster upgrade", upgrading, false, refusalClusterUpgrade, "5"},
		{"member without a business handler", memberServiceHandler(nil, nil, newBusinessRefusals()), false, refusalNoHandler, "2"},
		{"member not business-ready", memberServiceHandler(ok, nil, newBusinessRefusals()), false, refusalNoHandler, "2"},
		{"no leader observed", routedForward(t, 0, "").wrap(ok), false, refusalNoKnownLeader, "2"},
		{"route to the leader judged down", unreachable.wrap(ok), false, refusalLeaderUnreachable, "2"},
		{"forward to the leader failed", routedForward(t, 2, closedPort(t)).wrap(ok), false, refusalLeaderUnreachable, "2"},
		{"leader's end: forwarder without a certificate", http.HandlerFunc(leader.serveForwarded), false, refusalPeerUnidentified, "2"},
		{"leader's end: route not set up", http.HandlerFunc(newMemberForward(nil, newBusinessRefusals(), nil, nil, nil).serveForwarded), true, refusalForwardNotReady, "2"},
		{"server stopping", stopping, false, refusalStopping, "2"},
	}
	for _, tc := range cases {
		for _, path := range agentConnects {
			t.Run(tc.name+" "+path, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
				req.Header.Set("Sec-WebSocket-Version", "13")
				req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
				if tc.tls {
					req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{}}}
				}
				rec := httptest.NewRecorder()
				tc.handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusServiceUnavailable {
					t.Fatalf("status %d, want 503 (body %q)", rec.Code, rec.Body.String())
				}
				if got := rec.Header().Get(proto.RefusalHeader); got != tc.refusal {
					t.Fatalf("refusal %q, want %q", got, tc.refusal)
				}
				if got := rec.Header().Get("Retry-After"); got != tc.retryAfter {
					t.Fatalf("Retry-After %q, want %q", got, tc.retryAfter)
				}
				if got := rec.Header().Get("Cache-Control"); got != "no-store" {
					t.Fatalf("Cache-Control %q, want no-store", got)
				}
			})
		}
	}
}

// Every code a closed member refuses with for a state that passes by itself
// carries the same Retry-After; a state an operator has to end carries none,
// so the agent keeps its backoff instead of polling it every 2 s.
func TestEveryRefusalCodeCarriesRetryAfter(t *testing.T) {
	if closedRetryAfter != "2" {
		t.Fatalf("closed members ask agents back after %q s, want the documented 2", closedRetryAfter)
	}
	persistent := 0
	for _, code := range businessRefusalCodes {
		rec := httptest.NewRecorder()
		newBusinessRefusals().refuse(rec, httptest.NewRequest(http.MethodGet, agentConnectPath+"?lane=ctrl", nil), code)
		want := closedRetryAfter
		if proto.RefusalPersists(code) {
			want = ""
			persistent++
		}
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != want || rec.Header().Get(businessRefusalHeader) != code {
			t.Errorf("%s: %d, Retry-After %q (want %q), refusal %q", code, rec.Code, rec.Header().Get("Retry-After"), want, rec.Header().Get(businessRefusalHeader))
		}
	}
	if persistent != 5 {
		t.Fatalf("%d persistent codes in the list, want member_revoked, cluster_identity_conflict, cluster_data_superseded, target_not_current and forward_peer_not_admitted", persistent)
	}
}
