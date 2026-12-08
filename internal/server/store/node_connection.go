package store

// ConnectionStateForSession is the connection a client sees when the server
// knows whether this node has an authenticated control session. A stored
// online row can survive a server restart; without a session it is reconnecting
// until the ordinary heartbeat expiry settles it as offline. This projection
// never changes the stored heartbeat or the state placement reads.
func (n *Node) ConnectionStateForSession(connected bool) string {
	if n == nil {
		return ""
	}
	if connected {
		return NodeStateOnline
	}
	if n.State == NodeStateOnline {
		return NodeStateConnecting
	}
	return n.ConnectionState()
}

// AwaitsReconnection reports a node, as a client is shown it, that is in ADR
// 0074's wait for its agent: shown connecting because its stored state is
// online and this process holds no session for it, seen before, and not an
// offline node that recovery is bringing back. The wait ends when the
// session registers or when the ordinary disconnect and stale rules write
// the node offline. Call it on the projection, never on a stored row.
func (n *Node) AwaitsReconnection() bool {
	return n != nil && n.State == NodeStateConnecting && n.LastSeenAt != nil && !RecoveryUnderway(n.RecoveryPhase)
}
