package pushstate

import (
	"maps"
	"math"
	"slices"

	"gpuworks.ai/gpuworks/internal/server/fleetcap"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// fleetCapacityKind is the fleet capacity table: a privileged restriction
// whose caps combine by the tighter, with the kept nodes of every owner
// unioned; the core selects which nodes fit (capacity.go).
var fleetCapacityKind = &tableKind{
	name:   extapi.KindFleetCapacity,
	class:  extapi.Restrict,
	access: accessGranted,
	merge:  mergeMin,
	owns: func(o *ownership, table extapi.Table) *extapi.WireError {
		t := table.(*extapi.FleetCapacityV1)
		for _, f := range []struct {
			field  string
			notice *extapi.Notice
		}{{"refuse_node", &t.RefuseNode}, {"refuse_card", &t.RefuseCard}, {"hold", &t.Hold}} {
			if w := o.code(f.field+".code", "", f.notice); w != nil {
				return w
			}
		}
		return nil
	},
	count: func(extapi.Table) int { return 1 },
	normalize: func(table extapi.Table) extapi.Table {
		t := table.(*extapi.FleetCapacityV1)
		out := &extapi.FleetCapacityV1{Select: t.Select, RefuseNode: *normNotice(&t.RefuseNode), RefuseCard: *normNotice(&t.RefuseCard), Hold: *normNotice(&t.Hold)}
		for _, s := range t.Steps {
			out.Steps = append(out.Steps, extapi.CapacityStep{At: normTime(s.At), MaxNodesWithCards: copyInt(s.MaxNodesWithCards), MaxCards: copyInt(s.MaxCards)})
		}
		if len(t.Keep) > 0 {
			out.Keep = append([]int64(nil), t.Keep...)
		}
		return out
	},
	entries: func(t extapi.Table) map[string]any { return map[string]any{wholeTable: *t.(*extapi.FleetCapacityV1)} },
	whole:   true,
	rows: func(owner string, table extapi.Table, _ func(string) bool, params paramRows, r *pstate.Rows) {
		t := table.(*extapi.FleetCapacityV1)
		r.FleetCapacity = []pstate.FleetCapacity{{Owner: owner, Select: t.Select, RefuseNodeCode: t.RefuseNode.Code, RefuseCardCode: t.RefuseCard.Code, HoldCode: t.Hold.Code}}
		params.add(wholeTable, pstate.SlotRefuseNode, &t.RefuseNode)
		params.add(wholeTable, pstate.SlotRefuseCard, &t.RefuseCard)
		params.add(wholeTable, pstate.SlotHold, &t.Hold)
		for i, s := range t.Steps {
			r.CapacitySteps = append(r.CapacitySteps, pstate.CapacityStep{Owner: owner, Step: i, AtMS: atMS(s.At), MaxNodesWithCards: copyInt(s.MaxNodesWithCards), MaxCards: copyInt(s.MaxCards)})
		}
		for _, id := range t.Keep {
			r.CapacityKeep = append(r.CapacityKeep, pstate.CapacityKeep{Owner: owner, NodeID: id})
		}
	},
	empty: func() extapi.Table { return &extapi.FleetCapacityV1{} },
	load: func(r *pstate.Rows, l *loader) {
		capacity := func(owner string) (*extapi.FleetCapacityV1, bool) {
			t, ok := l.table(owner, extapi.KindFleetCapacity).(*extapi.FleetCapacityV1)
			return t, ok
		}
		for _, f := range r.FleetCapacity {
			if t, ok := capacity(f.Owner); ok {
				t.Select = f.Select
				t.RefuseNode = l.noticeValue(f.Owner, extapi.KindFleetCapacity, wholeTable, pstate.SlotRefuseNode, f.RefuseNodeCode)
				t.RefuseCard = l.noticeValue(f.Owner, extapi.KindFleetCapacity, wholeTable, pstate.SlotRefuseCard, f.RefuseCardCode)
				t.Hold = l.noticeValue(f.Owner, extapi.KindFleetCapacity, wholeTable, pstate.SlotHold, f.HoldCode)
			}
		}
		for _, s := range r.CapacitySteps {
			if t, ok := capacity(s.Owner); ok {
				t.Steps = append(t.Steps, extapi.CapacityStep{At: timeOf(s.AtMS), MaxNodesWithCards: copyInt(s.MaxNodesWithCards), MaxCards: copyInt(s.MaxCards)})
			}
		}
		for _, k := range r.CapacityKeep {
			if t, ok := capacity(k.Owner); ok {
				t.Keep = append(t.Keep, k.NodeID)
			}
		}
	},
	compile: func(owner string, t extapi.Table) any { return compileCapacity(owner, t.(*extapi.FleetCapacityV1)) },
	next: func(p *part, now int64) int64 {
		if c := capacityOf(p); c != nil {
			return nextAfter(len(c.steps), func(i int) int64 { return c.steps[i].at }, now)
		}
		return math.MaxInt64
	},
	combine: func(s *State, c *Combined, e *combineEnv) {
		s.combineCapacityLocked(c, e.now, e.soon, e.overrides)
		// The capacity selection's last outcome is kept until it runs
		// again.
		if e.prev != nil {
			c.capacity = e.prev.capacity
		}
	},
	changed: func(s *State, prev, c *Combined) ([]uint, bool) {
		// Asked once c is published: the selection reads the caps from
		// the snapshot.
		if prev == nil || prev.caps != c.caps || !slices.Equal(prev.keep, c.keep) || !sameHolds(map[uint]Hold{0: prev.capHold}, map[uint]Hold{0: c.capHold}) {
			s.sel.Request()
		}
		return nil, false
	},
	override:   overrideCapacity,
	entryValue: capacityEntry,
	impact:     capacityImpact,
}

// capacityImpact adds the nodes held for capacity that are released when
// no cap is left (a node another owner holds explicitly stays held), and
// the caps lifted or loosened.
func capacityImpact(s *State, with, without *Combined, im *Impact) {
	if with.caps.Limited() && !without.caps.Limited() {
		if snap := s.cur.Load().capacity; snap != nil {
			for id, n := range snap.nodes {
				if _, explicit := without.holds[id]; n.held && !explicit {
					im.Nodes = append(im.Nodes, id)
				}
			}
		}
	}
	if with.caps.NodesWithCards.Limited && without.caps.NodesWithCards != with.caps.NodesWithCards {
		im.Caps = append(im.Caps, EntryMaxNodesWithCards)
	}
	if with.caps.Cards.Limited && without.caps.Cards != with.caps.Cards {
		im.Caps = append(im.Caps, EntryMaxCards)
	}
}

// Override entries of a fleet capacity table: its two caps.
const (
	EntryMaxNodesWithCards = "max_nodes_with_cards"
	EntryMaxCards          = "max_cards"
)

type capacityPart struct {
	steps []capacityStep
	// keep are the node ids the table keeps first, ascending.
	keep       []uint
	refuseNode *messages.ProductError
	refuseCard *messages.ProductError
	hold       Hold
}

type capacityStep struct {
	at   int64
	caps fleetcap.Caps
}

// capacityOf is p's compiled fleet capacity, nil for a part of another
// kind.
func capacityOf(p *part) *capacityPart {
	c, _ := p.compiled.(*capacityPart)
	return c
}

func compileCapacity(owner string, t *extapi.FleetCapacityV1) *capacityPart {
	out := &capacityPart{
		refuseNode: productError(&t.RefuseNode, "a new node cannot join: the node capacity set by plugin "+owner+" is full"),
		refuseCard: productError(&t.RefuseCard, "a new node cannot join: the card capacity set by plugin "+owner+" is full"),
		hold:       holdOf(&t.Hold, "the node exceeds the fleet capacity set by plugin "+owner+" and takes no new work; what runs there keeps running"),
	}
	for _, s := range t.Steps {
		out.steps = append(out.steps, capacityStep{at: timeMS(s.At), caps: fleetcap.Caps{NodesWithCards: limitOf(s.MaxNodesWithCards), Cards: limitOf(s.MaxCards)}})
	}
	for _, id := range t.Keep {
		out.keep = append(out.keep, uint(id))
	}
	return out
}

func limitOf(v *int64) fleetcap.Limit {
	if v == nil {
		return fleetcap.Limit{}
	}
	return fleetcap.Limit{Limited: true, Max: *v}
}

// combineCapacityLocked fills c's caps, kept nodes and notices at now:
// per cap the tightest of every owner's step in force after the
// overrides (mergeMin), and the kept nodes of every owner unioned.
func (s *State) combineCapacityLocked(c *Combined, now int64, soon func(int64), overrides map[ownerKind]map[string]*Override) {
	var holdN, holdC Hold
	keep := map[uint]bool{}
	for _, p := range s.sortedParts(extapi.KindFleetCapacity, false) {
		pc := capacityOf(p)
		// The owners' kept nodes are unioned, whether or not a cap of
		// theirs is in force: keeping a node first never loosens a cap.
		for _, id := range pc.keep {
			unionFirst(keep, id, true)
		}
		steps := pc.steps
		at := func(i int) int64 { return steps[i].at }
		soon(nextAfter(len(steps), at, now))
		i := stepAt(len(steps), at, now)
		if i < 0 {
			continue
		}
		caps := steps[i].caps
		ov := overrides[ownerKind{p.owner, extapi.KindFleetCapacity}]
		caps.NodesWithCards = loosened(caps.NodesWithCards, ov[EntryMaxNodesWithCards])
		caps.Cards = loosened(caps.Cards, ov[EntryMaxCards])
		// The tighter cap wins; on a tie the owner first by id keeps its
		// notices.
		if tighter(c.caps.NodesWithCards, caps.NodesWithCards) {
			c.caps.NodesWithCards, c.refuseNode, holdN = caps.NodesWithCards, pc.refuseNode, pc.hold
		}
		if tighter(c.caps.Cards, caps.Cards) {
			c.caps.Cards, c.refuseCard, holdC = caps.Cards, pc.refuseCard, pc.hold
		}
	}
	// A held node shows the notice of the owner whose node cap binds, else
	// of the one whose card cap does.
	c.capHold = holdC
	if c.caps.NodesWithCards.Limited {
		c.capHold = holdN
	}
	if len(keep) > 0 {
		c.keep = slices.Sorted(maps.Keys(keep))
	}
}

// loosened is cap after an override of it.
func loosened(cap fleetcap.Limit, o *Override) fleetcap.Limit {
	switch {
	case o == nil || !cap.Limited:
		return cap
	case o.Action == OverrideDelete:
		return fleetcap.Limit{}
	case o.Value != nil && *o.Value > cap.Max:
		return fleetcap.Limit{Limited: true, Max: *o.Value}
	}
	return cap
}

// overrideCapacity checks an override of one of p's caps: the cap is in
// force now, and the override removes it or raises it.
func overrideCapacity(p *part, req OverrideRequest, now int64) *messages.ProductError {
	if req.Entry != EntryMaxNodesWithCards && req.Entry != EntryMaxCards {
		return overrideRejected(req, "no_entry", "a fleet capacity entry is one of its caps")
	}
	pc := capacityOf(p)
	i := stepAt(len(pc.steps), func(i int) int64 { return pc.steps[i].at }, now)
	if i < 0 {
		return overrideRejected(req, "no_entry", "no cap is in force yet")
	}
	cap := pc.steps[i].caps.Cards
	if req.Entry == EntryMaxNodesWithCards {
		cap = pc.steps[i].caps.NodesWithCards
	}
	switch {
	case !cap.Limited:
		return overrideRejected(req, "no_entry", "that cap is not set")
	case req.Action == OverrideDelete && req.Value == nil:
	case req.Action == OverrideLoosen && req.Value != nil:
		if *req.Value <= cap.Max {
			return overrideRejected(req, "not_looser", "an override only raises a cap")
		}
	default:
		return overrideRejected(req, "action", "delete takes no value; loosen takes the raised cap")
	}
	return nil
}

// capacityEntry is a cap's timeline: every step's instant and value of
// that cap.
func capacityEntry(table extapi.Table, entry string) any {
	t := table.(*extapi.FleetCapacityV1)
	type point struct {
		at  int64
		max *int64
	}
	var out []point
	for _, st := range t.Steps {
		v := st.MaxCards
		if entry == EntryMaxNodesWithCards {
			v = st.MaxNodesWithCards
		}
		out = append(out, point{timeMS(st.At), v})
	}
	return out
}
