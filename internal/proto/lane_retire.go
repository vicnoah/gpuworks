package proto

// A data lane the server replaces is retired rather than closed (ADR 0096):
// the server stops opening streams on it, keeps the tunnel streams already
// open until they end, and closes it once none is left.
const (
	// StreamLaneRetire is opened by the server on the data lane it retires,
	// before it resets the lane's other streams. It carries no payload: the
	// lane it arrives on is the one retired. The agent then redials a data
	// lane for its current session and closes the retired one once it has
	// no stream left. Only sent to an agent that declared CapDataLaneRetire.
	StreamLaneRetire = "lane.retire"
	// CapDataLaneRetire is an agent capability: the agent handles
	// StreamLaneRetire as above and keeps the lanes it retires (also those
	// of a ctrl connection it replaced itself) until their streams end. An
	// agent declares it when it opens a data lane itself: the data lane is
	// enabled and the connection is not server_dial.
	CapDataLaneRetire = "datalane.retire"
)
