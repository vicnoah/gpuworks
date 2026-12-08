//go:build linux && dqlite

package app

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// databaseAddressOf is the database address whose session address is the
// route listener's address: the session address is the database port plus
// one (sessionMemberAddress).
func databaseAddressOf(t *testing.T, route string) string {
	t.Helper()
	host, port, err := net.SplitHostPort(route)
	if err != nil {
		t.Fatal(err)
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 2 {
		t.Fatalf("route %q has no database port below it", route)
	}
	return net.JoinHostPort(host, strconv.Itoa(number-1))
}

// A member whose routes were noted before a third member joined (a restored
// seed that took two new members, an expansion) reaches that member once it
// leads, from the membership it confirms, without a restart (GWKS-755).
func TestMemberForwardReachesALeaderThatJoinedAfterItsRoutesWereNoted(t *testing.T) {
	var confirmed atomic.Pointer[[]store.ClusterTransportMember]
	c := newForwardClusterWith(t, func(m *forwardMember) {
		if m.id != 1 {
			return
		}
		m.forward.members = func() ([]store.ClusterTransportMember, bool) {
			list := confirmed.Load()
			if list == nil {
				return nil, false
			}
			return slices.Clone(*list), true
		}
	}, 1, 2, 3)
	seed := c.members[1]
	// The seed opened its database alone: its routes name members 1 and 2
	// at most, never the member that joined after it.
	seed.forward.mu.Lock()
	delete(seed.forward.routes, 3)
	seed.forward.mu.Unlock()

	c.lead(3)
	status, body, _ := forwardGet(t, seed.public.URL+"/before")
	if status != http.StatusServiceUnavailable {
		t.Fatalf("a member without a route to the leader answered %d %q; the test no longer starts from the reported gap", status, body)
	}

	members := []store.ClusterTransportMember{}
	for _, id := range []uint64{1, 2, 3} {
		members = append(members, store.ClusterTransportMember{ID: id, Address: databaseAddressOf(t, c.members[id].route.Addr().String()), Role: "voter"})
	}
	confirmed.Store(&members)
	deadline := time.Now().Add(15 * time.Second)
	for {
		status, body, header := forwardGet(t, seed.public.URL+"/after")
		if status == http.StatusOK && header.Get("X-Served-By") == "3" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the member never reached the leader that joined after it: last answer %d %q", status, body)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The route table is the confirmed membership: a member that joins is
// added, one that moves is moved and its proxy and connections dropped, one
// that leaves is removed. A list that repeats the table changes nothing, so
// a renewal every two seconds does not drop live connections; a list that
// does not name this member changes nothing either.
func TestMemberRoutesFollowTheConfirmedMembership(t *testing.T) {
	f := newMemberForward(nil, newBusinessRefusals(), nil, nil, nil)
	f.SetMemberIdentity(1, nil)
	f.SetMemberRoute(1, "127.0.0.1:9001")
	f.SetMemberRoute(2, "10.0.0.2:8001")
	f.peerTLS = func(context.Context, uint64, string) (*tls.Config, error) {
		return &tls.Config{MinVersion: tls.VersionTLS13}, nil
	}
	member := func(id uint64, address string) store.ClusterTransportMember {
		return store.ClusterTransportMember{ID: id, Address: address, Role: "voter"}
	}
	routes := func() map[uint64]string {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := map[uint64]string{}
		for id, address := range f.routes {
			out[id] = address
		}
		return out
	}
	want := func(step string, expected map[uint64]string) {
		t.Helper()
		got := routes()
		if len(got) != len(expected) {
			t.Fatalf("%s: routes %v, want %v", step, got, expected)
		}
		for id, address := range expected {
			if got[id] != address {
				t.Fatalf("%s: routes %v, want %v", step, got, expected)
			}
		}
	}

	f.routeMembers([]store.ClusterTransportMember{member(1, "127.0.0.1:9000"), member(2, "10.0.0.2:8000"), member(3, "10.0.0.3:8000")})
	want("a member joins", map[uint64]string{1: "127.0.0.1:9001", 2: "10.0.0.2:8001", 3: "10.0.0.3:8001"})

	kept := f.proxyTo(2)
	if kept == nil {
		t.Fatal("no proxy to a routed member")
	}
	f.routeMembers([]store.ClusterTransportMember{member(1, "127.0.0.1:9000"), member(2, "10.0.0.2:8000"), member(3, "10.0.0.3:8000")})
	if f.proxyTo(2) != kept {
		t.Fatal("a renewal that repeats the membership dropped the proxy to an unchanged member")
	}

	moved := f.proxyTo(3)
	f.routeMembers([]store.ClusterTransportMember{member(1, "127.0.0.1:9000"), member(2, "10.0.0.2:8000"), member(3, "10.0.0.30:8000")})
	want("a member moves", map[uint64]string{1: "127.0.0.1:9001", 2: "10.0.0.2:8001", 3: "10.0.0.30:8001"})
	if f.proxyTo(3) == moved {
		t.Fatal("the proxy to a member that moved still dials its old address")
	}

	f.routeMembers([]store.ClusterTransportMember{member(2, "10.0.0.2:8000"), member(3, "10.0.0.30:8000")})
	want("a list without this member", map[uint64]string{1: "127.0.0.1:9001", 2: "10.0.0.2:8001", 3: "10.0.0.30:8001"})
	f.routeMembers(nil)
	want("an empty list", map[uint64]string{1: "127.0.0.1:9001", 2: "10.0.0.2:8001", 3: "10.0.0.30:8001"})

	f.routeMembers([]store.ClusterTransportMember{member(1, "127.0.0.1:9000"), member(3, "10.0.0.30:8000")})
	want("a member leaves", map[uint64]string{1: "127.0.0.1:9001", 3: "10.0.0.30:8001"})
	if f.proxyTo(2) != nil {
		t.Fatal("a member that left still has a proxy")
	}
	f.mu.Lock()
	_, dialed := f.dialed[2]
	f.mu.Unlock()
	if dialed {
		t.Fatal("a member that left still has its dialed connections tracked")
	}
}
