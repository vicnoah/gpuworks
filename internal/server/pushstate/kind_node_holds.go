package pushstate

import (
	"slices"
	"sort"
	"strconv"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// nodeHoldsKind is the node holds table: a restriction that holds nodes
// out of scheduling, unioned over every owner (the owner first by id keeps
// its notice on a node two hold).
var nodeHoldsKind = &tableKind{
	name:   extapi.KindNodeHolds,
	class:  extapi.Restrict,
	access: accessApproved,
	merge:  mergeUnion,
	owns: func(o *ownership, table extapi.Table) *extapi.WireError {
		t := table.(*extapi.NodeHoldsV1)
		for _, id := range sortedNodeIDs(t) {
			n := t.Nodes[id]
			if w := o.code("nodes."+id+".code", id, &n); w != nil {
				return w
			}
		}
		return nil
	},
	count: func(t extapi.Table) int { return len(t.(*extapi.NodeHoldsV1).Nodes) },
	normalize: func(table extapi.Table) extapi.Table {
		t := table.(*extapi.NodeHoldsV1)
		out := &extapi.NodeHoldsV1{}
		if len(t.Nodes) > 0 {
			out.Nodes = make(map[string]extapi.Notice, len(t.Nodes))
			for id, n := range t.Nodes {
				out.Nodes[id] = *normNotice(&n)
			}
		}
		return out
	},
	entries: func(t extapi.Table) map[string]any {
		out := map[string]any{}
		for id, n := range t.(*extapi.NodeHoldsV1).Nodes {
			out[id] = n
		}
		return out
	},
	rows: func(owner string, table extapi.Table, keep func(string) bool, params paramRows, r *pstate.Rows) {
		t := table.(*extapi.NodeHoldsV1)
		for _, id := range sortedNodeIDs(t) {
			if !keep(id) {
				continue
			}
			n := t.Nodes[id]
			v, _ := strconv.ParseInt(id, 10, 64)
			r.NodeHolds = append(r.NodeHolds, pstate.NodeHold{Owner: owner, NodeID: v, Code: n.Code})
			params.add(id, pstate.SlotNode, &n)
		}
	},
	empty: func() extapi.Table { return &extapi.NodeHoldsV1{} },
	load: func(r *pstate.Rows, l *loader) {
		for _, h := range r.NodeHolds {
			if t, ok := l.table(h.Owner, extapi.KindNodeHolds).(*extapi.NodeHoldsV1); ok {
				if t.Nodes == nil {
					t.Nodes = map[string]extapi.Notice{}
				}
				id := strconv.FormatInt(h.NodeID, 10)
				t.Nodes[id] = l.noticeValue(h.Owner, extapi.KindNodeHolds, id, pstate.SlotNode, h.Code)
			}
		}
	},
	compile: func(owner string, table extapi.Table) any {
		t := table.(*extapi.NodeHoldsV1)
		holds := make(map[uint]Hold, len(t.Nodes))
		for id, n := range t.Nodes {
			v, err := strconv.ParseUint(id, 10, 0)
			if err != nil {
				continue
			}
			holds[uint(v)] = holdOf(&n, "the node is held out of scheduling by plugin "+owner)
		}
		return holds
	},
	combine: func(s *State, c *Combined, e *combineEnv) {
		// Explicit holds do not follow the clock: a recombination for a
		// step, a grace or an owner going down reuses them.
		if e.prev != nil && !e.dirty {
			c.holds = e.prev.holds
			return
		}
		c.holds = s.combineHoldsLocked(e.overrides)
	},
	changed: func(_ *State, prev, c *Combined) ([]uint, bool) {
		var was map[uint]Hold
		if prev != nil {
			was = prev.holds
		}
		return changedHolds(was, c.holds), false
	},
	// The nodes held now that no other owner holds.
	impact: func(_ *State, with, without *Combined, im *Impact) {
		for id := range with.holds {
			if _, still := without.holds[id]; !still {
				im.Nodes = append(im.Nodes, id)
			}
		}
	},
	override: func(p *part, req OverrideRequest, _ int64) *messages.ProductError {
		if _, ok := p.table.(*extapi.NodeHoldsV1).Nodes[req.Entry]; !ok {
			return overrideRejected(req, "no_entry", "the plugin does not hold that node")
		}
		if req.Action != OverrideDelete || req.Value != nil {
			return overrideRejected(req, "action", "a node hold can only be deleted")
		}
		return nil
	},
	entryValue: func(t extapi.Table, entry string) any {
		n, ok := t.(*extapi.NodeHoldsV1).Nodes[entry]
		if !ok {
			return nil
		}
		return n
	},
}

// holdsOf is p's compiled node holds, nil for a part of another kind.
func holdsOf(p *part) map[uint]Hold {
	h, _ := p.compiled.(map[uint]Hold)
	return h
}

// combineHoldsLocked is every owner's held nodes unioned (mergeUnion), the
// owner first by id keeping its notice on a node two hold, less the nodes
// an override released.
func (s *State) combineHoldsLocked(overrides map[ownerKind]map[string]*Override) map[uint]Hold {
	out := map[uint]Hold{}
	for _, p := range s.sortedParts(extapi.KindNodeHolds, false) {
		ov := overrides[ownerKind{p.owner, extapi.KindNodeHolds}]
		for id, h := range holdsOf(p) {
			if _, released := ov[nodeKey(id)]; released {
				continue
			}
			unionFirst(out, id, h)
		}
	}
	return out
}

// changedHolds are the nodes whose explicit hold differs between a and b,
// ascending; nil when none does.
func changedHolds(a, b map[uint]Hold) []uint {
	var out []uint
	for id, h := range a {
		if o, ok := b[id]; !ok || !sameHold(h, o) {
			out = append(out, id)
		}
	}
	for id := range b {
		if _, ok := a[id]; !ok {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// sortedNodeIDs are the node ids t holds, sorted as strings.
func sortedNodeIDs(t *extapi.NodeHoldsV1) []string {
	ids := make([]string, 0, len(t.Nodes))
	for id := range t.Nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
