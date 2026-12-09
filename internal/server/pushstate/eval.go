package pushstate

import (
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/countlimit"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/fleetcap"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// HoldSource is the scheduling holder source of every hold pushed state
// places: one source for all plugins, so the store records "plugins" on a
// held node and the hold's code says why.
const HoldSource = "plugins"

// Hold is the pushed state's answer for one node. Its fields are those of
// store.NodeHold, so a caller converts it directly; the zero value does not
// hold the node.
type Hold struct {
	Code     string
	Fallback string
	Params   map[string]any
}

// Banner is one notice above every console page.
type Banner struct {
	// ID is "<owner>.<banner id>" for a pushed banner.
	ID string
	// Severity is info, warning or danger.
	Severity string
	Notice   *messages.ProductError
	Link     string
}

// Combined is the one snapshot the hooks read: every owner's parts combined
// at one extclock instant. It is built whole and never modified after it is
// published.
type Combined struct {
	avail  map[featuregate.Key]featuregate.Availability
	absent featuregate.Availability

	caps fleetcap.Caps
	// keep is the union of every owner's kept nodes, ascending.
	keep       []uint
	refuseNode *messages.ProductError
	refuseCard *messages.ProductError
	capHold    Hold

	holds    map[uint]Hold
	capacity *capacitySnap

	bannersAll   []Banner
	bannersAdmin []Banner

	// actionRows are the action restrictions merged by key
	// (extapi.RestrictionKey), and actions their compiled form, which the
	// management API reads per request; nil when no row is in force.
	actionRows map[string]extapi.ActionRestriction
	actions    *auth.ActionRestrictions

	// countRows are the count limits merged by key (extapi.CountLimitKey),
	// and countLimits their compiled form, which the count limit checks
	// read; nil when no row is in force.
	countRows   map[string]countlimit.Limit
	countLimits *countlimit.Limits
}

// capacitySnap is the core capacity selection's last outcome: the caps it
// used and every node it placed, so a node it has not seen yet is judged
// against the room left.
type capacitySnap struct {
	caps  fleetcap.Caps
	keep  []uint
	nodes map[uint]capacityNode
	kept  fleetcap.Usage
	full  bool
	hold  Hold
}

type capacityNode struct {
	cards int64
	held  bool
}

// answer is the capacity hold on a node with cards cards. A node the
// selection placed with the same cards keeps its place. Otherwise (a node
// not placed yet, or one whose cards changed) it is held only if counting
// it would take the fleet past a cap; the selection, woken by the fleet
// change, places it properly within the floor.
func (c *capacitySnap) answer(id uint, cards int64) Hold {
	if c == nil || !c.caps.Limited() || cards <= 0 {
		return Hold{}
	}
	n, known := c.nodes[id]
	switch {
	case known && n.held:
		return c.hold
	case known && n.cards == cards:
		return Hold{}
	case known && n.cards > 0:
		if cards < n.cards || c.caps.Fits(fleetcap.Usage{Nodes: c.kept.Nodes, Cards: c.kept.Cards + cards - n.cards}) {
			return Hold{}
		}
		return c.hold
	}
	if c.full || !c.caps.Fits(c.kept.Plus(cards)) {
		return c.hold
	}
	return Hold{}
}

// Evaluator is every answer pushed state gives on a hot path: the feature
// gate's source on every extension request, the node insert guard, the
// scheduling holder inside the status writer's transaction and the console
// banners. The app wires the hooks through this interface only, and each
// method answers from the published snapshot with one atomic load and map
// lookups, allocating nothing; TestHooksDoNotAllocate measures every method
// listed here, so a new hot answer joins this interface and that test.
type Evaluator interface {
	featuregate.Source
	GuardNode(nodesWithCards, ownedCards int) *messages.ProductError
	Hold(id uint, ownedCards int) Hold
	Banners(admin bool) []Banner
	ActionRestrictions() *auth.ActionRestrictions
	CountLimits() *countlimit.Limits
}

var _ Evaluator = (*State)(nil)

// ActionRestrictions are the action restrictions in force (ADR 0101
// decision 6), every owner's rows intersected: one atomic load. The
// management API reads them once per request and asks them with map
// lookups (auth.Claims.Decide); nil restricts nothing.
func (s *State) ActionRestrictions() *auth.ActionRestrictions { return s.cur.Load().actions }

// CountLimits are the count limits in force (ADR 0102 decision 1), every
// owner's rows combined by the lowest max: one atomic load. The launch
// path and the write checks read them through countlimit.Counter; nil
// limits nothing.
func (s *State) CountLimits() *countlimit.Limits { return s.cur.Load().countLimits }

// Availability answers featuregate.Source: one atomic load and one map
// lookup. A key no installed package answers for is locked with
// FEATURE_PROVIDER_ABSENT (hidden where the key is concealed).
func (s *State) Availability(k featuregate.Key) featuregate.Availability {
	c := s.cur.Load()
	if av, ok := c.avail[k]; ok {
		return av
	}
	return c.absent
}

// GuardNode answers a node insert (store.NodeEnrollmentGuard) from the
// fleet before the node joins: refused while the counted nodes or cards
// already fill a cap. A node that joins without cards is counted when they
// are reported, and held if it then exceeds a cap.
func (s *State) GuardNode(nodesWithCards, ownedCards int) *messages.ProductError {
	c := s.cur.Load()
	if c.caps.NodesWithCards.Limited && int64(nodesWithCards) >= c.caps.NodesWithCards.Max {
		return c.refuseNode
	}
	if c.caps.Cards.Limited && int64(ownedCards) >= c.caps.Cards.Max {
		return c.refuseCard
	}
	return nil
}

// Hold answers the scheduling holder for one node (store.SchedulingHolder
// under HoldSource): an explicit hold first, then fleet capacity. It runs in
// the writer's transaction on every status report and never requests a
// recompute; the capacity selection is woken by the fleet topic instead.
func (s *State) Hold(id uint, ownedCards int) Hold {
	c := s.cur.Load()
	if h, ok := c.holds[id]; ok {
		return h
	}
	return c.capacity.answer(id, int64(ownedCards))
}

// Banners are the notices above every console page for a viewer: all of
// them for an administrator, those meant for everyone otherwise.
func (s *State) Banners(admin bool) []Banner {
	c := s.cur.Load()
	if admin {
		return c.bannersAdmin
	}
	return c.bannersAll
}
