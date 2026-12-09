//go:build linux && dqlite

package app

import (
	"context"
	"crypto/tls"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// answersNothingOnMemberPaths makes m's public business answer a member
// route path as the real API router does: not found. The member's own
// public listener then answers such a path only by what wrap does with it.
func answersNothingOnMemberPaths(m *forwardMember) {
	business := m.forward.local
	m.public.Config.Handler = m.forward.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, memberRoutePrefix) {
			http.NotFound(w, r)
			return
		}
		business.ServeHTTP(w, r)
	}))
}

// The member route's own paths are not public. On a member's public
// listener a /_member/ path is not found and is not forwarded: a client
// cannot reach the leader's member route through another member, where it
// would be answered as that member.
func TestMemberRoutePathsAreNotPublic(t *testing.T) {
	c := newForwardClusterWith(t, answersNothingOnMemberPaths, 1, 2, 3)
	var asked atomic.Int64
	for _, m := range c.members {
		m.forward.answers = func(string) MemberAnswerer {
			return func(context.Context, []byte) ([]byte, error) { asked.Add(1); return []byte("answered"), nil }
		}
	}
	c.lead(1)
	for _, m := range []*forwardMember{c.members[1], c.members[3]} {
		for _, request := range []struct{ method, path string }{
			{http.MethodPost, memberAskPrefix + "fake"},
			{http.MethodGet, memberReachPath},
			{http.MethodGet, memberStallsPath},
			{http.MethodGet, memberRoutePrefix + "anything"},
		} {
			before := asked.Load()
			req, err := http.NewRequest(request.method, m.public.URL+request.path, strings.NewReader("x"))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if got := asked.Load() - before; got != 0 {
				t.Errorf("%s %s on member %d's public listener reached a module (%d answers)", request.method, request.path, m.id, got)
			}
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s on member %d's public listener = %d; want 404", request.method, request.path, m.id, resp.StatusCode)
			}
		}
	}
}

// On the member route, a member-only path answers the member's own request
// and refuses one that carries a client's address: a forwarded client
// request, which never reaches a module whatever let it through.
func TestForwardedRequestNeverReachesAMemberOnlyPath(t *testing.T) {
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
	post := func(forwarded bool) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, "https://"+leader.route.Addr().String()+memberAskPrefix+"fake", strings.NewReader("x"))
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
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := post(true); status != http.StatusNotFound || asked.Load() != 0 {
		t.Fatalf("a forwarded request to a member-only path = %d with %d module answers; want 404 and none", status, asked.Load())
	}
	if status := post(false); status != http.StatusOK || asked.Load() != 1 {
		t.Fatalf("the member's own question = %d with %d module answers; want 200 and one", status, asked.Load())
	}
}
