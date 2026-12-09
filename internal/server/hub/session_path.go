package hub

import (
	"net"
	"sync/atomic"
)

// How an agent's connection reached this hub decides what some of its ends
// say about the agent (ADR 0110 decision 11).
//
// A session another member relays over the member route rides that member's
// own connection to this hub: when it ends as session_closed,
// ctrl_write_failed or relay_lost, the hub cannot tell the agent leaving the
// entry member from the entry member stopping, crashing or losing its route.
// Such an end keeps the node; an agent that really vanished is written
// offline by the stale sweep (stale_nodes), on its last heartbeat.
//
// A session this member's own relay runs in-process (RelayInProcess) ends
// when that relay moves the agent to another member, because another member
// leads: the connection ends then for the same reason DropSessions ends
// sessions, so it ends as leader_changed and keeps the node, whichever of the
// two comes first.

// sessionPath is how a session's connection reached the hub. The zero value
// is a direct connection.
type sessionPath struct {
	// memberRoute: another member relays the connection over the member
	// route (WithRelayedSessionID).
	memberRoute bool
	// moved, for a connection this member's relay runs in-process, is set by
	// the relay before it closes the connection to move the agent to another
	// member (inProcessRelayConn.MoveAway).
	moved *atomic.Bool
	// serverDial: the server dialed the agent (server_dial); its next
	// connection comes from the server's redial, not the agent's.
	serverDial bool
}

// routeEnds are the ends of a member-route session that keep its node: each
// says only that the connection carrying the session ended.
var routeEnds = map[string]bool{
	retireSessionClosed: true,
	endCtrlWriteFailed:  true,
	endRelayLost:        true,
}

// keepsNode reports whether the session's end leaves the node's stored state
// alone: by the reason's own policy, or because the connection came over the
// member route and the reason says only that it ended.
func (s *Session) keepsNode(reason string) bool {
	return endPolicies[reason].keepNode || (s.path.memberRoute && routeEnds[reason])
}

// movedAway reports whether this member's relay moved the session's agent to
// another member.
func (p sessionPath) movedAway() bool { return p.moved != nil && p.moved.Load() }

// inProcessRelayConn is the relay's end of an in-process connection to this
// hub. MoveAway marks the session on the other end as moved to another
// member; the relay calls it before closing the connection for that reason
// (AgentRelay serveEnd).
type inProcessRelayConn struct {
	net.Conn
	moved *atomic.Bool
}

// MoveAway marks the connection's session as moved to the member that leads
// now; the close that follows ends it as leader_changed.
func (c inProcessRelayConn) MoveAway() { c.moved.Store(true) }

// relayMover is a relay end that can say why it is closing.
type relayMover interface{ MoveAway() }

// RelayInProcess opens a connection to this hub for a relay in this process
// (agent_relay.go) and runs the agent session on it until the session ends;
// it returns the relay's end. sessionID is the identity the relay gave the
// agent. A session whose relay moves it away (MoveAway) ends as
// leader_changed.
func (h *Hub) RelayInProcess(lane, sessionID, remote string) net.Conn {
	near, far := net.Pipe()
	moved := new(atomic.Bool)
	go h.serveRelayedConn(far, lane, sessionID, remote, sessionPath{moved: moved})
	return inProcessRelayConn{Conn: near, moved: moved}
}
