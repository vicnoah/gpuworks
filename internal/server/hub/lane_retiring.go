package hub

import (
	"sync"

	"github.com/libp2p/go-yamux/v5"
)

// retiringLanes indexes, by node, the data lanes retiring on this hub,
// whichever of the node's sessions retired them. A revoked end (Kick: a new
// node token, the node deleted or gone from its cluster) closes all of them,
// the tunnels on them with them: once its credentials are taken back or it is
// deleted, no lane of the node carries traffic any more. A session's own
// lanes record does not reach the lanes an earlier session of the node
// retired, and no session at all may hold the node when it is deleted.
//
// A lane enters when its retirement starts (retireLane, once the session work
// counted it) and leaves when the retirement returns (drainRetiredLane), by
// itself, closed by closeNode, or at StopSessions. Nothing of a node is left
// once its last retiring lane has gone. Memory only.
type retiringLanes struct {
	mu     sync.Mutex
	byNode map[string]map[*yamux.Session]struct{}
	// ids are the node ids of the UUIDs in byNode, for a deletion that
	// names its nodes by id (Hub.KickNodes).
	ids map[uint]string
}

func (r *retiringLanes) add(node string, id uint, lane *yamux.Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byNode == nil {
		r.byNode, r.ids = map[string]map[*yamux.Session]struct{}{}, map[uint]string{}
	}
	lanes := r.byNode[node]
	if lanes == nil {
		lanes = map[*yamux.Session]struct{}{}
		r.byNode[node] = lanes
	}
	lanes[lane] = struct{}{}
	if id != 0 {
		r.ids[id] = node
	}
}

func (r *retiringLanes) remove(node string, id uint, lane *yamux.Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if lanes := r.byNode[node]; lanes != nil {
		delete(lanes, lane)
		if len(lanes) == 0 {
			delete(r.byNode, node)
			delete(r.ids, id)
		}
	}
}

// nodesOf answers the UUIDs of the nodes ids that have lanes retiring.
func (r *retiringLanes) nodesOf(ids map[uint]bool) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for id := range ids {
		if node, ok := r.ids[id]; ok {
			out = append(out, node)
		}
	}
	return out
}

// closeNode closes every lane retiring for node, outside the index's lock;
// each lane's retirement then returns and leaves the index.
func (r *retiringLanes) closeNode(node string) {
	r.mu.Lock()
	lanes := make([]*yamux.Session, 0, len(r.byNode[node]))
	for lane := range r.byNode[node] {
		lanes = append(lanes, lane)
	}
	r.mu.Unlock()
	for _, lane := range lanes {
		_ = lane.Close()
	}
}

// count reports how many lanes are retiring for node.
func (r *retiringLanes) count(node string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.byNode[node])
}
