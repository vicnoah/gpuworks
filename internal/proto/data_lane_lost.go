package proto

// A data lane another control-plane member forwards to the leader can stop
// carrying while the agent's control connection, which took another path,
// still does. The leader pings such a lane itself, closes it when it stops
// answering, and tells the agent over the control connection (ADR 0110
// decision 10.6): on the cut path the close never reaches the agent, and the
// member forwarding the lane has not judged its own route yet, so the
// agent's end looks alive.
const (
	// TDataLaneLost is sent server→agent on the ctrl stream with a
	// DataLaneLost body. The agent closes its current data lane when it is
	// the lane named, and dials a new one at once; a notice naming another
	// lane (one already replaced) is ignored. An agent that predates the
	// notice ignores it as an unknown envelope.
	TDataLaneLost = "data.lane_lost"
)

// DataAck is the body of the TDataAck the server writes on an agent_dial data
// lane. LaneID names the lane for a later TDataLaneLost; a server that
// predates it writes no body, and an agent that predates it reads none.
type DataAck struct {
	LaneID string `json:"lane_id,omitempty"`
}

// DataLaneLost is the body of TDataLaneLost: the lane the leader closed.
type DataLaneLost struct {
	LaneID string `json:"lane_id"`
}
