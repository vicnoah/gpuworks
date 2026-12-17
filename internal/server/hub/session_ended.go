package hub

// sessionEndedError is an RPC to a node that did not get an answer because
// the node's session ended: it closed while the call waited, or there was no
// session when the call was made. It names the node, so a caller that talks
// to two nodes (a peer copy) knows whose session ended.
type sessionEndedError struct {
	nodeUUID string
	// notConnected is a call made with no session for the node.
	notConnected bool
}

func (e *sessionEndedError) Error() string {
	if e.notConnected {
		return "node not connected: " + e.nodeUUID
	}
	return "node session closed: " + e.nodeUUID
}

func sessionClosed(nodeUUID string) error { return &sessionEndedError{nodeUUID: nodeUUID} }

func nodeNotConnected(nodeUUID string) error {
	return &sessionEndedError{nodeUUID: nodeUUID, notConnected: true}
}
