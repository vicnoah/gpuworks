//go:build linux && dqlite

package cluster

import (
	"context"
	"crypto/tls"
	"database/sql/driver"
	"io"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/canonical/go-dqlite/v3/client"
	dqlitedriver "github.com/canonical/go-dqlite/v3/driver"
	"golang.org/x/sys/unix"

	"gpuworks.ai/gpuworks/internal/server/cluster/identity"
	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
)

// The accepting side of this policy runs in the database process and is
// tested with it. These tests cover the connections this process dials.
func TestMemberDialAppliesPeerSocketPolicy(t *testing.T) {
	member := newTestTransport(t).admit(t, "127.0.0.1")
	for name, config := range map[string]*tls.Config{"plain": nil, "tls": member.dial} {
		t.Run(name, func(t *testing.T) {
			var listener net.Listener
			var err error
			if config == nil {
				listener, err = net.Listen("tcp", "127.0.0.1:0")
			} else {
				listener, err = tls.Listen("tcp", "127.0.0.1:0", member.listen)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			go func() {
				for {
					accepted, err := listener.Accept()
					if err != nil {
						return
					}
					go func() {
						defer accepted.Close()
						if secured, ok := accepted.(*tls.Conn); ok {
							_ = secured.Handshake()
						}
						_, _ = io.Copy(io.Discard, accepted)
					}()
				}
			}()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, err := dialMember(ctx, config, listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if secured, ok := conn.(*tls.Conn); ok {
				// The handshake verified the certificate against the dialed
				// host: the fixture's dial configuration names no server.
				conn = secured.NetConn()
			}
			raw, err := conn.(*net.TCPConn).SyscallConn()
			if err != nil {
				t.Fatal(err)
			}
			for _, check := range []struct {
				name                string
				level, option, want int
			}{
				{"user_timeout_ms", unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, 3000},
				{"keepalive_enabled", unix.SOL_SOCKET, unix.SO_KEEPALIVE, 1},
				{"keepalive_idle_seconds", unix.IPPROTO_TCP, unix.TCP_KEEPIDLE, 1},
				{"keepalive_interval_seconds", unix.IPPROTO_TCP, unix.TCP_KEEPINTVL, 1},
				{"keepalive_count", unix.IPPROTO_TCP, unix.TCP_KEEPCNT, 3},
			} {
				var value int
				var socketErr error
				err := raw.Control(func(fd uintptr) { value, socketErr = unix.GetsockoptInt(int(fd), check.level, check.option) })
				if err != nil || socketErr != nil {
					t.Fatalf("read %s: control=%v socket=%v", check.name, err, socketErr)
				}
				if value != check.want {
					t.Errorf("dialed connection %s=%d want %d", check.name, value, check.want)
				}
			}
		})
	}
}

func TestMemberDialRefusesAnUnnamedHostAndAnotherAuthority(t *testing.T) {
	member := newTestTransport(t).admit(t, "127.0.0.1")
	if _, err := memberDialServerName("9001"); err == nil {
		t.Fatal("address without a host was named")
	}
	stranger := newTestTransport(t).admit(t, "127.0.0.1")
	listener, err := tls.Listen("tcp", "127.0.0.1:0", stranger.listen)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			accepted, err := listener.Accept()
			if err != nil {
				return
			}
			_ = accepted.(*tls.Conn).Handshake()
			accepted.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if conn, err := dialMember(ctx, member.dial, listener.Addr().String()); err == nil {
		conn.Close()
		t.Fatal("member of another authority was accepted")
	}
}

func TestPeerSocketPolicyRejectsUnsupportedAndClosedSockets(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	if err := configureDatabasePeerSocket(left); err == nil {
		t.Fatal("unsupported connection accepted")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	peer, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	peer.Close()
	if err := configureDatabasePeerSocket(peer); err == nil {
		t.Fatal("closed socket accepted after option failure")
	}
}

func TestNativeDatabasePeerLivenessDoesNotExpireHealthyConnections(t *testing.T) {
	requireDatabaseHelper(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	serverTLS, clientTLS := databaseTestTLS(t)
	cfg := databaseTLSConfig(t, serverTLS, clientTLS)
	db, err := OpenDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seeds := client.NewInmemNodeStore()
	if err := seeds.Set(ctx, []client.NodeInfo{{ID: db.ID, Address: db.Address}}); err != nil {
		t.Fatal(err)
	}
	native, err := dqlitedriver.New(seeds, dqlitedriver.WithDialFunc(client.DialFuncWithTLS(client.DefaultDialFunc, clientTLS)))
	if err != nil {
		t.Fatal(err)
	}
	connector, err := native.OpenConnector(cfg.Name)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := connector.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn := raw.(*dqlitedriver.Conn)
	defer conn.Close()
	check := func() {
		t.Helper()
		rows, err := conn.QueryContext(ctx, "SELECT 1", nil)
		if err != nil {
			t.Fatal("same native wire failed", err)
		}
		values := make([]driver.Value, 1)
		if err := rows.Next(values); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if values[0] != int64(1) {
			t.Fatalf("native SELECT=%v", values)
		}
	}
	check()
	// Same pinned native connection survives both idle keepalive ACKs and busy
	// SQL beyond the policy timeout. No sql.DB retry can mask a reconnect.
	time.Sleep(6 * time.Second)
	check()
	started := time.Now()
	cycles := 0
	for time.Since(started) < 6*time.Second {
		check()
		cycles++
		time.Sleep(150 * time.Millisecond)
	}
	t.Logf("same healthy native connection: idle6s busy%s cycles=%d", time.Since(started), cycles)
}

// At a tier that elects later than slow-storage the limit of a member route
// grows with it, so that a connection is not closed at the moment the
// election timeout runs out. An SQL connection to a member's database keeps
// the fixed limit at every tier: on the leader, a follower gone dark inside
// a write transaction holds the write lock until its connection is closed,
// and at slow-storage@200ms the grown limit of 12 s held every member's
// writes, the five-second grants and proofs included, for about 16 s
// (GWKS-907). The dial also offers the SQL protocol name, by which the
// database process gives its end of the connection the same fixed limit.
func TestOnlyMemberRoutesGrowTheirLivenessWithTheStorageTier(t *testing.T) {
	at200, err := storagetier.SlowStorage.WithLatency(200 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	previous := processStorageTier.Load()
	t.Cleanup(func() { processStorageTier.Store(previous) })
	UseStorageTier(at200)
	if got := PeerLivenessLimit(); got != 12*time.Second {
		t.Fatalf("member route limit at %s = %s, want 12s", at200, got)
	}
	if got := SQLConnectionLivenessLimit(); got != 3*time.Second {
		t.Fatalf("SQL connection limit at %s = %s, want 3s", at200, got)
	}
	member := newTestTransport(t).admit(t, "127.0.0.1")
	offered := make(chan []string, 1)
	listen := member.listen.Clone()
	previousConfig := listen.GetConfigForClient
	listen.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		offered <- slices.Clone(hello.SupportedProtos)
		if previousConfig != nil {
			return previousConfig(hello)
		}
		return nil, nil
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", listen)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		accepted, err := listener.Accept()
		if err != nil {
			return
		}
		defer accepted.Close()
		if err := accepted.(*tls.Conn).Handshake(); err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, accepted)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := dialMember(ctx, member.dial, listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	secured := conn.(*tls.Conn)
	if protos := <-offered; !slices.Equal(protos, []string{identity.SQLConnectionProtocol}) {
		t.Fatalf("SQL dial offered %q, want [%s]", protos, identity.SQLConnectionProtocol)
	}
	if got := secured.ConnectionState().NegotiatedProtocol; got != "" {
		t.Fatalf("a database process that does not name the protocol negotiated %q", got)
	}
	read := func(conn net.Conn, option int) int {
		t.Helper()
		raw, err := conn.(*net.TCPConn).SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		var value int
		var socketErr error
		if err := raw.Control(func(fd uintptr) { value, socketErr = unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, option) }); err != nil || socketErr != nil {
			t.Fatalf("read option %d: %v %v", option, err, socketErr)
		}
		return value
	}
	if got := read(secured.NetConn(), unix.TCP_USER_TIMEOUT); got != 3000 {
		t.Errorf("SQL dial user_timeout_ms = %d, want 3000", got)
	}
	if got := read(secured.NetConn(), unix.TCP_KEEPCNT); got != 3 {
		t.Errorf("SQL dial keepalive_count = %d, want 3", got)
	}

	routeListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer routeListener.Close()
	route, err := net.Dial("tcp", routeListener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer route.Close()
	if err := ConfigureMemberRouteSocket(route); err != nil {
		t.Fatal(err)
	}
	if got := read(route, unix.TCP_KEEPCNT); got != 12 {
		t.Errorf("member route keepalive_count = %d, want 12", got)
	}
}
