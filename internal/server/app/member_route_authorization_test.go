//go:build linux && dqlite

package app

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The member route authorizes two kinds of call apart (ADR 0109 decision 5).
// A member's own call carries no forwarding mark and may reach only the
// member-only paths; a forwarded client request carries the mark and may
// reach only what the public listener serves. Neither kind reaches the
// other's handlers, whatever path it names.
func TestMemberRouteAuthorizesOwnCallsApartFromForwardedRequests(t *testing.T) {
	c := newForwardCluster(t, 1, 2)
	var asked atomic.Int64
	for _, m := range c.members {
		m.forward.answers = func(string) MemberAnswerer {
			return func(context.Context, []byte) ([]byte, error) { asked.Add(1); return []byte("answered"), nil }
		}
	}
	c.lead(1)
	follower, leader := c.members[2], c.members[1]
	config := &tls.Config{Certificates: []tls.Certificate{follower.cert}, RootCAs: c.pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: config}, Timeout: 5 * time.Second}
	call := func(method, path string, forwarded bool) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, "https://"+leader.route.Addr().String()+path, strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		if forwarded {
			req.Header.Set(memberForwardRemoteHeader, "198.51.100.7:4242")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("X-Served-By")
	}
	drain := func() {
		for {
			select {
			case <-leader.seen:
			default:
				return
			}
		}
	}
	for _, tc := range []struct {
		name      string
		method    string
		path      string
		forwarded bool
		status    int
		servedBy  string
		answers   int64
	}{
		{"a forwarded business request is served", http.MethodGet, "/api/v1/nodes", true, http.StatusOK, "1", 0},
		{"a forwarded request to a member question", http.MethodPost, memberAskPrefix + "fake", true, http.StatusNotFound, "", 0},
		{"a forwarded request to another member-only path", http.MethodGet, memberRoutePrefix + "elsewhere", true, http.StatusNotFound, "", 0},
		{"the member's own question is answered", http.MethodPost, memberAskPrefix + "fake", false, http.StatusOK, "", 1},
		{"the member's own probe of the route is answered", http.MethodGet, memberReachPath, false, http.StatusNoContent, "", 0},
		{"a forwarded probe of the route", http.MethodGet, memberReachPath, true, http.StatusNotFound, "", 0},
		{"the member's own stall question is answered", http.MethodGet, memberStallsPath, false, http.StatusOK, "", 0},
		{"the stall question by another method", http.MethodPost, memberStallsPath, false, http.StatusMethodNotAllowed, "", 0},
		{"a forwarded stall question", http.MethodGet, memberStallsPath, true, http.StatusNotFound, "", 0},
		{"the member's own call to a business path", http.MethodGet, "/api/v1/nodes", false, http.StatusNotFound, "", 0},
		{"the member's own call to an agent connect", http.MethodGet, agentConnectPath, false, http.StatusNotFound, "", 0},
		{"the member's own call to an unknown member-only path", http.MethodGet, memberRoutePrefix + "elsewhere", false, http.StatusNotFound, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drain()
			before := asked.Load()
			status, servedBy := call(tc.method, tc.path, tc.forwarded)
			if status != tc.status || servedBy != tc.servedBy {
				t.Errorf("%s %s (forwarded=%t) = %d served by %q; want %d served by %q", tc.method, tc.path, tc.forwarded, status, servedBy, tc.status, tc.servedBy)
			}
			if got := asked.Load() - before; got != tc.answers {
				t.Errorf("%s %s (forwarded=%t) reached a module %d times; want %d", tc.method, tc.path, tc.forwarded, got, tc.answers)
			}
			if tc.servedBy == "" {
				select {
				case r := <-leader.seen:
					t.Errorf("%s %s (forwarded=%t) reached the leader's business handler as %s", tc.method, tc.path, tc.forwarded, r.URL.Path)
				default:
				}
			}
		})
	}
}

// The route's probe likewise answers only a member's own call.
func TestRouteProbeNeedsTheMembersOwnCall(t *testing.T) {
	f := newMemberForward(nil, newBusinessRefusals(), nil, nil, nil)
	probe := func(kind memberCall) int {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, memberReachPath, nil)
		if kind != memberCallUnknown {
			r = r.WithContext(withMemberCall(r.Context(), kind))
		}
		w := httptest.NewRecorder()
		f.serveReach(w, r)
		return w.Code
	}
	for _, kind := range []memberCall{memberCallUnknown, memberCallForwarded} {
		if status := probe(kind); status != http.StatusNotFound {
			t.Errorf("a probe of kind %d = %d; want 404", kind, status)
		}
	}
	// The member's own probe reaches the answer: this member observes no
	// leader, so it says it does not lead.
	if status := probe(memberCallOwn); status != http.StatusServiceUnavailable {
		t.Errorf("the member's own probe = %d; want 503 not_the_leader", status)
	}
}

// A member-only handler checks the kind of call itself: a question that did
// not arrive as the member's own call is not answered, even if a dispatch
// above it let it through.
func TestMemberQuestionNeedsTheMembersOwnCall(t *testing.T) {
	var asked atomic.Int64
	f := newMemberForward(nil, newBusinessRefusals(), nil, nil, nil)
	f.answers = func(string) MemberAnswerer {
		return func(context.Context, []byte) ([]byte, error) { asked.Add(1); return []byte("answered"), nil }
	}
	ask := func(r *http.Request) int {
		t.Helper()
		w := httptest.NewRecorder()
		f.serveAsk(w, r)
		return w.Code
	}
	bare := httptest.NewRequest(http.MethodPost, memberAskPrefix+"fake", strings.NewReader("x"))
	if status := ask(bare); status != http.StatusNotFound || asked.Load() != 0 {
		t.Errorf("a question with no call kind = %d with %d answers; want 404 and none", status, asked.Load())
	}
	forwarded := bare.Clone(withMemberCall(context.Background(), memberCallForwarded))
	if status := ask(forwarded); status != http.StatusNotFound || asked.Load() != 0 {
		t.Errorf("a forwarded question = %d with %d answers; want 404 and none", status, asked.Load())
	}
	own := httptest.NewRequest(http.MethodPost, memberAskPrefix+"fake", strings.NewReader("x"))
	own = own.WithContext(withMemberCall(own.Context(), memberCallOwn))
	if status := ask(own); status != http.StatusOK || asked.Load() != 1 {
		t.Errorf("the member's own question = %d with %d answers; want 200 and one", status, asked.Load())
	}
}
