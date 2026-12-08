// Package benchqueue decides which queued benchmark runs may start (ADR 0124
// decision 3). It is a pure rule over the runs not yet finished: the store
// applies it inside the write transaction that creates or admits a run, and
// the read model applies it to say where a queued run stands. It imports
// nothing from this repository.
package benchqueue

import (
	"cmp"
	"slices"
)

// The kinds of overlap between two runs. Two runs conflict when they generate
// load from the same place, measure the same deployment, or measure engines on
// the same node.
const (
	// KindLoadOrigin: the same load origin; "server" is an origin like any
	// other, so two server-driven runs conflict this way.
	KindLoadOrigin = "load_origin"
	// KindDeployment: the same managed deployment.
	KindDeployment = "deployment"
	// KindTargetNode: different deployments whose leaders share a node.
	KindTargetNode = "target_node"
)

// Kinds lists every kind in the order a conflict is reported: when two runs
// overlap in several ways, the first kind in this list names it.
var Kinds = []string{KindLoadOrigin, KindDeployment, KindTargetNode}

// Run is what the rule needs of a run not yet finished.
type Run struct {
	ID   uint
	Name string
	// Queued is true for a run waiting to be admitted; false for a run already
	// pending or running, which occupies its origin, deployment and node.
	Queued     bool
	LoadOrigin string
	// DeploymentID is the managed deployment the run measures; zero for an
	// external target.
	DeploymentID uint
	// TargetNodeID is the node of the measured deployment's leader where it
	// is now; zero when there is none.
	TargetNodeID uint
}

// Blocker is one run that holds a queued run back, and how they overlap.
type Blocker struct {
	RunID   uint
	RunName string
	Kind    string
}

// Standing is where one queued run stands.
type Standing struct {
	// Admit is true when no pending or running run, and no queued run with a
	// smaller id, conflicts with this one.
	Admit bool
	// Position is 1 plus the number of conflicting queued runs with a smaller
	// id: the run is next among the runs it contends with when it is 1.
	Position int
	// Blockers name, for each way the run overlaps, the oldest run that holds
	// it there: at most one per kind, in the order of Kinds.
	Blockers []Blocker
}

// Conflict reports how a and b overlap, "" when they do not.
func Conflict(a, b Run) string {
	switch {
	case a.LoadOrigin == b.LoadOrigin:
		return KindLoadOrigin
	case a.DeploymentID != 0 && a.DeploymentID == b.DeploymentID:
		return KindDeployment
	case a.TargetNodeID != 0 && a.TargetNodeID == b.TargetNodeID:
		return KindTargetNode
	}
	return ""
}

// Queue is the occupancy of the runs not yet finished, built in one pass over
// them: for each origin, deployment and node, the oldest run holding it, and
// how many queued runs wait on each key and each pair of keys, so a queued
// run's position is counted without comparing runs pairwise.
type Queue struct {
	origin     map[string]Run
	deployment map[uint]Run
	node       map[uint]Run
	counts     map[countKey]int
	standings  map[uint]Standing
}

type countKey struct {
	origin     string
	deployment uint
	node       uint
	mask       uint8
}

const (
	maskOrigin uint8 = 1 << iota
	maskDeployment
	maskNode
)

// Evaluate places every run not yet finished: pending and running runs occupy
// their keys first, then queued runs in id order each take their standing and
// then occupy their keys too, so a queued run waiting itself still holds back
// the later ones it conflicts with and conflicting runs start first come,
// first served. The order of runs in the argument does not matter.
func Evaluate(runs []Run) *Queue {
	q := &Queue{
		origin:     map[string]Run{},
		deployment: map[uint]Run{},
		node:       map[uint]Run{},
		counts:     map[countKey]int{},
		standings:  map[uint]Standing{},
	}
	var queued []Run
	for _, run := range sortedByID(runs) {
		if run.Queued {
			queued = append(queued, run)
			continue
		}
		q.occupy(run)
	}
	for _, run := range queued {
		q.standings[run.ID] = q.Place(run)
		q.occupy(run)
		q.count(run)
	}
	return q
}

// Standing is where queued run id stands; false when id was not a queued run.
func (q *Queue) Standing(id uint) (Standing, bool) {
	s, ok := q.standings[id]
	return s, ok
}

// Admissible lists the queued runs that may be admitted now, in id order.
func (q *Queue) Admissible(runs []Run) []uint {
	var out []uint
	for _, run := range sortedByID(runs) {
		if s, ok := q.standings[run.ID]; ok && s.Admit {
			out = append(out, run.ID)
		}
	}
	return out
}

// Place is where a run newer than every evaluated run would stand if it
// queued now: what a create decides with, and what a refusal reports as the
// position the run would take.
func (q *Queue) Place(run Run) Standing {
	var blockers []Blocker
	if holder, ok := q.origin[run.LoadOrigin]; ok {
		blockers = append(blockers, Blocker{RunID: holder.ID, RunName: holder.Name, Kind: KindLoadOrigin})
	}
	if holder, ok := q.deployment[run.DeploymentID]; ok && run.DeploymentID != 0 && !blockedBy(blockers, holder.ID) {
		blockers = append(blockers, Blocker{RunID: holder.ID, RunName: holder.Name, Kind: KindDeployment})
	}
	if holder, ok := q.node[run.TargetNodeID]; ok && run.TargetNodeID != 0 && !blockedBy(blockers, holder.ID) {
		blockers = append(blockers, Blocker{RunID: holder.ID, RunName: holder.Name, Kind: KindTargetNode})
	}
	return Standing{Admit: len(blockers) == 0, Position: 1 + q.waitingAhead(run), Blockers: blockers}
}

func blockedBy(blockers []Blocker, id uint) bool {
	for _, b := range blockers {
		if b.RunID == id {
			return true
		}
	}
	return false
}

func (q *Queue) occupy(run Run) {
	if _, ok := q.origin[run.LoadOrigin]; !ok {
		q.origin[run.LoadOrigin] = run
	}
	if run.DeploymentID != 0 {
		if _, ok := q.deployment[run.DeploymentID]; !ok {
			q.deployment[run.DeploymentID] = run
		}
	}
	if run.TargetNodeID != 0 {
		if _, ok := q.node[run.TargetNodeID]; !ok {
			q.node[run.TargetNodeID] = run
		}
	}
}

// count records a queued run under every non-empty combination of its keys.
func (q *Queue) count(run Run) {
	for mask := uint8(1); mask <= maskOrigin|maskDeployment|maskNode; mask++ {
		if key, ok := keyOf(run, mask); ok {
			q.counts[key]++
		}
	}
}

// waitingAhead counts the queued runs already evaluated that share at least
// one key with run: the union of the three sets, by inclusion and exclusion
// over the per-combination counts.
func (q *Queue) waitingAhead(run Run) int {
	n := 0
	for mask := uint8(1); mask <= maskOrigin|maskDeployment|maskNode; mask++ {
		key, ok := keyOf(run, mask)
		if !ok {
			continue
		}
		if bits(mask)%2 == 1 {
			n += q.counts[key]
		} else {
			n -= q.counts[key]
		}
	}
	return n
}

// keyOf is run's key for the combination mask; false when the combination
// names a key the run does not have (no deployment, no node).
func keyOf(run Run, mask uint8) (countKey, bool) {
	key := countKey{mask: mask}
	if mask&maskOrigin != 0 {
		key.origin = run.LoadOrigin
	}
	if mask&maskDeployment != 0 {
		if run.DeploymentID == 0 {
			return countKey{}, false
		}
		key.deployment = run.DeploymentID
	}
	if mask&maskNode != 0 {
		if run.TargetNodeID == 0 {
			return countKey{}, false
		}
		key.node = run.TargetNodeID
	}
	return key, true
}

func bits(mask uint8) int {
	n := 0
	for ; mask != 0; mask &= mask - 1 {
		n++
	}
	return n
}

func sortedByID(runs []Run) []Run {
	out := slices.Clone(runs)
	slices.SortFunc(out, func(a, b Run) int { return cmp.Compare(a.ID, b.ID) })
	return out
}
