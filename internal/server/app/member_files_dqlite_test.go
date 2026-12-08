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
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/hub"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// streamCluster is three members assembled as a generation is: an App on a
// store of the replicated backend run by the real database process, whose
// module registered a receiver through its Host; memberHandler builds the
// member route from the App, and the members reach each other over the
// real mutual-TLS route on loopback.
//
// What stands in for production: one store serves every member, as the
// members share one database; the route's certificates come from a test
// authority and every member is admitted; the leader each member observes
// is set by the test.
type streamCluster struct {
	t         *testing.T
	authority *forwardCluster
	st        *store.Store
	members   map[uint64]*streamMember
}

type streamMember struct {
	id      uint64
	app     *App
	host    *Host
	runtime *memberRuntime
	route   net.Listener
	dir     string
	handed  atomic.Int64
}

func newStreamCluster(t *testing.T) *streamCluster {
	t.Helper()
	requireChainDatabaseHelper(t)
	st, err := store.OpenRuntimeWith(t.Context(), filepath.Join(t.TempDir(), "gpuworks.db"), bus.New(), store.OpenOptions{Backend: store.ReplicatedBackend()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	c := &streamCluster{t: t, authority: newForwardCluster(t), st: st, members: map[uint64]*streamMember{}}
	log := slog.New(slog.DiscardHandler)
	for _, id := range []uint64{1, 2, 3} {
		dataDir := t.TempDir()
		set := &extensionSet{}
		app := &App{store: st, hub: hub.New(st, log), log: log, ext: set}
		m := &streamMember{id: id, app: app, dir: filepath.Join(dataDir, "member-files", "pkg")}
		// The module's Init: a receiver registered through its Host.
		m.host = &Host{name: "pkg", dataDir: dataDir, reg: set, app: app}
		m.host.ReceiveMemberFiles(MemberFileReceiver{Dir: m.dir, MaxBytes: MemberFileLimit, Received: func(context.Context, string, string) error {
			m.handed.Add(1)
			return nil
		}})
		set.closed = true
		c.members[id] = m
		c.start(m)
	}
	for _, m := range c.members {
		c.route(m)
	}
	t.Cleanup(func() {
		for _, m := range c.members {
			_ = m.runtime.forward.CloseMemberSessions(context.Background())
			m.app.hub.StopSessions()
		}
	})
	return c
}

// start makes the member's route from its App, as a new generation does,
// and serves it on a new loopback address.
func (c *streamCluster) start(m *streamMember) {
	c.t.Helper()
	m.runtime = &memberRuntime{business: m.app, borrowed: true, refusals: newBusinessRefusals(), bundle: &enrollmentBundle{}, route: &memberRoute{}}
	m.app.ha = m.runtime
	_ = m.app.memberHandler(http.NotFoundHandler())
	forward := m.runtime.forward
	if forward == nil {
		c.t.Fatal("the member handler built no member route")
	}
	forward.withoutReach = true
	forward.leader = func(context.Context) (uint64, error) { return 1, nil }
	cert := c.authority.certificate(fmt.Sprintf("member-%d", m.id), int64(m.id)+40)
	serverTLS := &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: c.authority.pool, MinVersion: tls.VersionTLS13}
	peerTLS := func(context.Context, uint64, string) (*tls.Config, error) {
		return &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: c.authority.pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13}, nil
	}
	if err := forward.SetMemberSecureTransport(m.id, serverTLS, peerTLS, func(context.Context, *x509.Certificate) error { return nil }); err != nil {
		c.t.Fatal(err)
	}
	route, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		c.t.Fatal(err)
	}
	m.route = route
	go func() { _ = forward.ServeMemberSessions(route) }()
}

// route tells every member where m's route is now.
func (c *streamCluster) route(m *streamMember) {
	for _, peer := range c.members {
		if peer.runtime != nil && peer.runtime.forward != nil {
			peer.runtime.forward.SetMemberRoute(m.id, m.route.Addr().String())
		}
		if peer.route != nil {
			m.runtime.forward.SetMemberRoute(peer.id, peer.route.Addr().String())
		}
	}
}

// restart stops m's route as its process ending would, and starts it again
// on a new address with the same data directory.
func (c *streamCluster) restart(m *streamMember) {
	c.t.Helper()
	_ = m.runtime.forward.CloseMemberSessions(context.Background())
	c.start(m)
	c.route(m)
}

// A 600 MiB package reaches the two other members over the real route and
// is checked there; one piece damaged on the way to member 2 is refused and
// sent again; member 3 restarts while it receives, and the transfer resumes
// from what it held.
//
//	GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 \
//	  go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestMemberFileStreamsAPackageToTheOtherMembers$'
func TestMemberFileStreamsAPackageToTheOtherMembers(t *testing.T) {
	c := newStreamCluster(t)
	const size = 600 << 20
	path, digest := randomFile(t, size, 600)
	sender := c.members[1]

	damaged := tap(t, sender.runtime.forward, 2)
	damaged.damage.Store(1)

	// Member 3 restarts once it holds 128 MiB.
	var (
		mu        sync.Mutex
		restarted bool
		before    int64
		after     []int64
	)
	restart := make(chan struct{})
	progress3 := func(held, _ int64) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case restarted:
			after = append(after, held)
		case held >= 128<<20 && before == 0:
			before = held
			close(restart)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	errs := make(chan error, 2)
	go func() { errs <- sender.host.SendMemberFile(ctx, 2, path, digest, nil) }()
	go func() { errs <- sender.host.SendMemberFile(ctx, 3, path, digest, progress3) }()
	select {
	case <-restart:
		c.restart(c.members[3])
		mu.Lock()
		restarted = true
		mu.Unlock()
	case err := <-errs:
		t.Fatalf("a transfer ended before member 3 held 128 MiB: %v", err)
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}

	for _, id := range []uint64{2, 3} {
		m := c.members[id]
		kept := filepath.Join(m.dir, digest)
		if got, err := memberFileSHA256(kept); err != nil || got != digest {
			t.Fatalf("member %d keeps %s with SHA-256 %s (%v), want %s", id, kept, got, err, digest)
		}
		if held, complete, _ := memberFileHeld(m.dir, digest); !complete || held != size {
			t.Fatalf("member %d holds %d bytes, complete %t", id, held, complete)
		}
		if m.handed.Load() != 1 {
			t.Fatalf("member %d's module was handed the file %d times, want once", id, m.handed.Load())
		}
	}
	if damaged.refused.Load() != 1 {
		t.Fatalf("member 2 refused %d pieces, want the one damaged on the way", damaged.refused.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(after) == 0 || after[0] < before {
		t.Fatalf("after the restart member 3 was first seen holding %v, want at least the %d bytes it held before", after, before)
	}
}
