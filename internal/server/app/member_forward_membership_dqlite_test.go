//go:build linux && dqlite

package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/hub"
)

// GWKS-755 with real database processes: the first member's routes are
// what its database showed when it opened alone (a seed restored with
// cluster restore --offline, then given two new members). Once a member that
// joined after it leads, the seed forwards business to that member after its
// next membership grant, as the material proof takes one every few seconds,
// without a restart. The seed is assembled as a business generation is
// (memberHandler builds its member forward); the other two serve the route
// on their session addresses and name themselves in each answer.
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 GPUWORKS_DQLITE_CLIENT=upstream \
//	  go test -tags dqlite -count=1 -run TestNativeSeedForwardsToALeaderThatJoinedAfterItOpened ./internal/server/app/
func TestNativeSeedForwardsToALeaderThatJoinedAfterItOpened(t *testing.T) {
	requireChainDatabaseHelper(t)
	f := newCandidateGrantFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	log := slog.New(slog.DiscardHandler)
	authority := newForwardCluster(t)
	generation, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	// The seed has not confirmed a membership since it opened.
	f.stores[0].ForgetConfirmedClusterMembership()

	var seed *memberForward
	var seedPublic *httptest.Server
	for i, db := range f.databases {
		id := db.ID
		named := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Served-By", fmt.Sprint(id))
			fmt.Fprintf(w, "member=%d", id)
		})
		var forward *memberForward
		if i == 0 {
			business := &App{store: f.stores[0], hub: hub.New(f.stores[0], log), log: log}
			runtime := &memberRuntime{business: business, borrowed: true, refusals: newBusinessRefusals()}
			business.ha = runtime
			handler := business.memberHandler(named)
			if forward = runtime.forward; forward == nil {
				t.Fatal("the member handler built no member forward")
			}
			seed, seedPublic = forward, httptest.NewServer(withinGeneration(generation, handler))
			t.Cleanup(seedPublic.Close)
		} else {
			forward = newMemberForward(log, newBusinessRefusals(), nil, nil, nil)
			forward.local = named
		}
		forward.leader = func(ctx context.Context) (uint64, error) {
			leader, err := db.Leader(ctx)
			return leader.ID, err
		}
		cert := authority.certificate(fmt.Sprintf("member-%d", id), int64(i)+10)
		serverTLS := &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: authority.pool, MinVersion: tls.VersionTLS13}
		peerTLS := func(context.Context, uint64, string) (*tls.Config, error) {
			return &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: authority.pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13}, nil
		}
		if err := forward.SetMemberSecureTransport(id, serverTLS, peerTLS, func(context.Context, *x509.Certificate) error { return nil }); err != nil {
			t.Fatal(err)
		}
		address := sessionMemberAddress(db.Address)
		route, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatalf("member %d cannot listen on its session address %s: %v", id, address, err)
		}
		// The seed's only route is its own: its database had no other
		// member when it opened.
		forward.SetMemberRoute(id, route.Addr().String())
		go func() { _ = forward.ServeMemberSessions(route) }()
		t.Cleanup(func() { _ = forward.CloseMemberSessions(context.Background()) })
	}

	joined := f.databases[2].ID
	if from := opsLeader(t, ctx, f.databases); from != joined {
		leaderChangeTransfer(t, ctx, f.databases, 1, from, joined)
	}
	opsEventually(t, "the seed observing the member that joined after it as leader", func() bool {
		observed, known := seed.observedLeader()
		return known && observed == joined
	})
	url := seedPublic.URL + "/api/v1/nodes"
	if status, body := memberMembershipGet(t, url); status != http.StatusServiceUnavailable {
		t.Fatalf("before its next grant the seed answered %d %q; the test no longer starts from the reported gap", status, body)
	}

	// What the material proof does every few seconds.
	if _, _, err := f.stores[0].GrantClusterMembershipKeys(ctx, f.expected(), []string{f.keys[0]}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		status, body := memberMembershipGet(t, url)
		if status == http.StatusOK && body == fmt.Sprintf("member=%d", joined) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the seed did not reach the leader that joined after it within 30 s of its grant: last answer %d %q", status, body)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func memberMembershipGet(t *testing.T, url string) (int, string) {
	t.Helper()
	status, body, _ := forwardGet(t, url)
	return status, body
}
