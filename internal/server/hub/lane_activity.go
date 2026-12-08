package hub

import (
	"context"
	"net"
	"sync/atomic"
	"time"
)

// laneActivity is what the leader's check of a current lane another member
// forwards (watchCurrentLane) reads besides the pong: what the lane delivered,
// and the state of the TCP connection between the leader and the forwarding
// member (ADR 0110 decision 10.6). The check judges that leg, not the agent's:
// the pong is answered by the agent across its own network, so on its own it
// would take an agent whose uplink or downlink is congested for a dead path.
// The lane counts as answering at a sample when any of these holds:
//   - a byte arrived from the agent's side since the ping or the last time it
//     counted (a transfer up, the pong queued behind it);
//   - the forwarding member's kernel acknowledged something within
//     legAckFresh: data the leader wrote, or a keepalive probe, which the
//     leader's end of the member route sends after 1 s idle (decision 10.5);
//   - the forwarding member advertises a shut receive window and answered the
//     last probe of it: its relay has stopped reading because the agent's end
//     has, which is backpressure, not a cut. The window is read from Linux 6.2.
//
// On a cut leg none holds once legAckFresh has passed, so a lane is judged
// dead at most legAckFresh plus a ping timeout after the cut, as sampled. What the leg
// does not show is left to the agent's own keepalive and the forwarding
// member's verdict: a relay stuck at the forwarding member, an agent whose
// own link to it is gone, and a cut while the window is already shut (its
// next probe can be up to two minutes away).
//
// The check of a direct lane on a cluster member (ADR 0110 decision 10.8)
// has no leg: only the bytes read count besides the pong.
type laneActivity struct {
	read atomic.Uint64
	// leg reads the TCP state of the leader's end of the lane; nil where it
	// cannot be read (not Linux, not TCP).
	leg func() (legReading, bool)
}

// legAckFresh is how recent the forwarding member's last acknowledgement must
// be for the leg to count as answering: one keepalive idle second, a probe
// interval's worth of round trip and scheduling to spare.
const legAckFresh = 1500 * time.Millisecond

// legReading is one TCP_INFO reading of the leg (tcpLegOf).
type legReading struct {
	lastAck time.Duration // since the forwarding member's kernel last acknowledged anything
	// windowKnown: the kernel reports the peer's window (Linux 6.2 and later).
	windowKnown bool
	// shutAndAnswered: the peer advertises a shut window and has answered the
	// last probe of it.
	shutAndAnswered bool
}

// answering reports whether the reading shows the forwarding member's kernel
// taking part in the connection.
func (r legReading) answering() bool {
	return r.lastAck <= legAckFresh || r.shutAndAnswered
}

// laneProgress is one reading of laneActivity.
type laneProgress struct {
	read uint64
	leg  bool // the leg was read and answers
}

// mark is the reading a ping starts from: only the bytes read, since
// progressedSince never compares the leg with an earlier reading. A lane
// whose pong comes before the first sample reads no TCP_INFO at all.
func (a *laneActivity) mark() laneProgress {
	if a == nil {
		return laneProgress{}
	}
	return laneProgress{read: a.read.Load()}
}

// load reads the lane's activity now; nil reports nothing ever.
func (a *laneActivity) load() laneProgress {
	if a == nil {
		return laneProgress{}
	}
	p := laneProgress{read: a.read.Load()}
	if a.leg != nil {
		if r, ok := a.leg(); ok {
			p.leg = r.answering()
		}
	}
	return p
}

// progressedSince reports whether the lane counts as answering now, before
// being the reading at the ping or at the last time it counted: a byte read
// since, or the leg answering.
func (p laneProgress) progressedSince(before laneProgress) bool {
	return p.read != before.read || p.leg
}

// activityConn is a connection whose reads laneActivity counts.
type activityConn struct {
	net.Conn
	activity *laneActivity
}

func (c activityConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.activity.read.Add(uint64(n))
	}
	return n, err
}

type relayedConnKey struct{}

// WithRelayedConn records, on a connection the member route accepted, that
// connection, before any TLS or WebSocket wrapping: for a data lane the
// member route marked as relayed (WithRelayedSessionID), the leader's check
// reads its TCP state to judge the leg to the forwarding member (ADR 0110
// decision 10.6). Only the member route sets it, from its server's
// ConnContext.
func WithRelayedConn(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, relayedConnKey{}, conn)
}

// relayedLeg is the TCP state reader of the connection WithRelayedConn
// recorded, or nil: none recorded, not TCP underneath, or not Linux
// (tcpLegOf).
func relayedLeg(ctx context.Context) func() (legReading, bool) {
	conn, _ := ctx.Value(relayedConnKey{}).(net.Conn)
	if conn == nil {
		return nil
	}
	return tcpLegOf(conn)
}
