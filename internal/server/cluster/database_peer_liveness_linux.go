//go:build linux && dqlite

package cluster

import (
	"errors"
	"net"
	"time"

	"golang.org/x/sys/unix"
)

// Clear blackholed member sessions with headroom inside the initial
// five-second membership grant. Acknowledged healthy connections have no
// absolute age limit. This process applies it to the connections it dials;
// the database process applies the same policy to the ones it accepts.
const databasePeerLivenessTimeout = 3 * time.Second

// SQLConnectionLivenessLimit is the liveness limit of a connection a server
// dials to a member's database port: every one of them carries SQL, never
// Raft. It does not grow with the storage tier. A follower that goes dark
// inside a write transaction on the leader holds the leader's write lock
// until the leader's end of its connection is closed, and every write of
// every member waits behind it, the membership grants and proofs included,
// whose five-second limit does not grow with the tier either (GWKS-907).
// The database process gives an accepted connection that offered
// identity.SQLConnectionProtocol the same limit, and only a Raft
// connection the stretched one (PeerLivenessLimit).
func SQLConnectionLivenessLimit() time.Duration { return databasePeerLivenessTimeout }

// configureDatabasePeerSocket gives an SQL connection to a member's database
// the full bound: keepalive, and the same limit on data left unacknowledged
// (TCP_USER_TIMEOUT). The database process reads its peers promptly, so a
// window that stays shut for the limit is a dead peer there.
func configureDatabasePeerSocket(conn net.Conn) error {
	tcp, err := peerTCP(conn)
	if err != nil {
		return err
	}
	limit := SQLConnectionLivenessLimit()
	if err := setPeerKeepAlive(tcp, limit); err != nil {
		return err
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return err
	}
	var socketErr error
	controlErr := raw.Control(func(fd uintptr) {
		socketErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(limit/time.Millisecond))
	})
	return errors.Join(controlErr, socketErr)
}

// PeerLivenessLimit is how long a Raft connection between database
// processes, or a member route (ConfigureMemberRouteSocket), may go without
// answering keepalive probes before the kernel closes it. At a tier whose
// election timeout reaches the limit, a connection would be closed at the
// very moment the leader steps down for want of answers; the limit grows
// with the tier so that the election decides first. SQL connections keep
// the fixed limit (SQLConnectionLivenessLimit).
func PeerLivenessLimit() time.Duration {
	return ProcessStorageTier().Stretch(databasePeerLivenessTimeout)
}

// ConfigureMemberRouteSocket gives a member-route connection (business
// forwarded to the leader, a relay's agent session, data lanes forwarded byte
// for byte; ADR 0110 decision 10.5) the keepalive half of the database
// members' bound: a probe every second once it is idle for one, the
// connection closed after PeerLivenessLimit of them go unanswered. The kernel
// answers probes, so a peer that is busy or waiting on storage is not taken
// for a dead one.
//
// It sets no TCP_USER_TIMEOUT. The kernel applies that limit to a shut
// receive window too: a reader that stops reading for the limit (a leader
// whose storage stalls under an upload, a slow client downloading through a
// follower, an agent's slower link under a model push) would have a healthy
// connection cut. Keepalive probes are not sent while data is unacknowledged,
// so a connection that has data outstanding when the path goes dark is not
// bounded here; the route's down verdict closes the follower's end of it
// (member_forward_reach.go).
func ConfigureMemberRouteSocket(conn net.Conn) error {
	tcp, err := peerTCP(conn)
	if err != nil {
		return err
	}
	return setPeerKeepAlive(tcp, PeerLivenessLimit())
}

func peerTCP(conn net.Conn) (*net.TCPConn, error) {
	tcp, ok := conn.(*net.TCPConn)
	if !ok || tcp == nil {
		return nil, errors.New("a member connection requires TCP")
	}
	return tcp, nil
}

func setPeerKeepAlive(tcp *net.TCPConn, limit time.Duration) error {
	return tcp.SetKeepAliveConfig(net.KeepAliveConfig{Enable: true, Idle: time.Second, Interval: time.Second, Count: int(limit / time.Second)})
}
