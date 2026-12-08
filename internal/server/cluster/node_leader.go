package cluster

import (
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
)

// NodeLeader is what this member's own database node says about its leader
// (ADR 0109 decision 14): since when it has had none, and whether that began
// with its stepping down for want of a majority's contact. A member answers
// readyz from it without asking anything.
type NodeLeader struct {
	// Known is false while the node knows no leader.
	Known bool
	// Since is when the node stopped knowing one; zero while it knows one.
	Since time.Time
	// NoMajority says the span began, or came to include, a step-down for
	// lack of a majority's contact.
	NoMajority bool
	// NonVoter says the node's own configuration names it a stand-by or a
	// spare: it never campaigns or leads, and the node answers such a member
	// no leader whatever it follows.
	NonVoter bool
}

// nodeLeadership keeps a NodeLeader from two producers: the node's role
// records, which say when it lost and found a leader, and a periodic local
// query of the node, which stands in for records the database process
// dropped. A record is the node's own account and its time is when the
// event happened; a query answer counts only when it began after the last
// record it would overrule.
type nodeLeadership struct {
	mu sync.Mutex
	// since is when the node stopped knowing a leader; zero while it knows
	// one. It starts at the process start: a node knows no leader then.
	since      time.Time
	noMajority bool
	// foundAt is when a record or a query last found a leader.
	foundAt time.Time
	// voter is what the last query read of the node's own role; known is
	// false until a query has read it.
	voter, voterKnown bool
}

func newNodeLeadership(started time.Time) *nodeLeadership {
	return &nodeLeadership{since: started}
}

// lost records that the node stopped knowing a leader at at. The earliest
// time of a span stands; a step-down for lack of a majority marks it
// whenever it comes.
func (l *nodeLeadership) lost(at time.Time, noMajority bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.since.IsZero() {
		l.since = at
		l.noMajority = noMajority
		return
	}
	l.noMajority = l.noMajority || noMajority
}

// found records that the node knew a leader at at.
func (l *nodeLeadership) found(at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.since, l.noMajority = time.Time{}, false
	if at.After(l.foundAt) {
		l.foundAt = at
	}
}

// answered applies one local query that began at began. A node that names a
// leader ends a span that began before the query; a voter's node that names
// none starts a span at began when no record has, unless a record found a
// leader after the query began. voter reports the node's role as the same
// query read it; known is false when the query could not read it.
func (l *nodeLeadership) answered(began time.Time, leader bool, voter, known bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if known {
		l.voter, l.voterKnown = voter, true
	}
	switch {
	case leader:
		if !l.since.IsZero() && began.After(l.since) {
			l.since, l.noMajority = time.Time{}, false
			l.foundAt = began
		}
	case known && voter && l.since.IsZero() && began.After(l.foundAt):
		// A dropped record of a campaign or a step-down: the span starts
		// no earlier than this query. A step-down's reason is not visible
		// to a query, so it counts as an ordinary span.
		l.since = began
	}
}

// state is the current NodeLeader.
func (l *nodeLeadership) state() NodeLeader {
	if l == nil {
		return NodeLeader{Known: true}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return NodeLeader{
		Known:      l.since.IsZero(),
		Since:      l.since,
		NoMajority: l.noMajority,
		NonVoter:   l.voterKnown && !l.voter,
	}
}

// NodeLeaderHold is how long a member's node may know no leader before its
// readyz answers 503 (ADR 0109 decision 14): one election timeout of the
// tier, and no less than 2 s, so that an election that succeeds in one round
// does not take the member out of the entry.
func NodeLeaderHold(tier storagetier.Tier) time.Duration {
	return max(tier.ElectionTimeout(), 2*time.Second)
}

// Lost reports whether a member should answer readyz 503 no_known_leader at
// now: its node stepped down for want of a majority and knows no leader
// since, or has known none for longer than hold. A node that is not a voter
// never campaigns or leads, so it is never lost.
func (n NodeLeader) Lost(now time.Time, hold time.Duration) bool {
	if n.Known || n.NonVoter {
		return false
	}
	return n.NoMajority || now.Sub(n.Since) > hold
}
