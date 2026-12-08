package cluster

import (
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
)

// trackedLeadership is a tracker whose records feed a node leadership that
// starts knowing no leader at the fixed start of at.
func trackedLeadership(t *testing.T) (*roleTracker, *nodeLeadership) {
	t.Helper()
	tracker, _ := trackerFor(t)
	tracker.leadership = newNodeLeadership(start)
	return tracker, tracker.leadership
}

var start = time.Unix(1700000000, 0)

func ms(n int64) time.Time { return start.Add(time.Duration(n) * time.Millisecond) }

// The node's own records say when it lost and found a leader, and whether it
// stepped down for want of a majority (ADR 0109 decision 14).
func TestNodeLeaderFollowsTheRoleRecords(t *testing.T) {
	const hold = 2 * time.Second
	for _, tc := range []struct {
		name    string
		records []string
		// want is the state after the records; lostAt the first time from
		// the span's start at which that state is lost (zero: never within a
		// minute).
		want   NodeLeader
		lostAt time.Time
	}{
		{"a process just started knows no leader", nil,
			NodeLeader{Since: start}, ms(2001)},
		{"a follower that hears its leader knows one", []string{
			at(100) + " event=following leader=1 leader_address=a term=2"},
			NodeLeader{Known: true}, time.Time{}},
		{"a leader that steps down for want of a majority is lost at once", []string{
			at(0) + " event=state old=FOLLOWER new=LEADER term=2 id=1 address=a",
			at(5000) + " event=step_down reason=no_majority_contact term=2 contacts=1 voters=3",
			at(5000) + " event=state old=LEADER new=FOLLOWER term=2 id=1 address=a"},
			NodeLeader{Since: ms(5000), NoMajority: true}, ms(5000)},
		{"a leader that steps down for a higher term waits the hold", []string{
			at(0) + " event=state old=FOLLOWER new=LEADER term=2 id=1 address=a",
			at(5000) + " event=step_down reason=higher_term was=LEADER term=2 new_term=3 from=2"},
			NodeLeader{Since: ms(5000)}, ms(7001)},
		{"a follower that campaigns waits the hold from its campaign", []string{
			at(100) + " event=following leader=1 leader_address=a term=2",
			at(4000) + " event=election_start reason=election_timeout term=2 leader=1 since_leader_contact_ms=3000 timeout_ms=2400",
			at(6400) + " event=election_retry reason=no_majority_of_votes term=3 timeout_ms=2400"},
			NodeLeader{Since: ms(4000)}, ms(6001)},
		{"a campaign that is won ends it", []string{
			at(100) + " event=following leader=1 leader_address=a term=2",
			at(4000) + " event=election_start reason=election_timeout term=2 leader=1",
			at(4500) + " event=state old=CANDIDATE new=LEADER term=3 id=2 address=b"},
			NodeLeader{Known: true}, time.Time{}},
		{"a won election alone ends it", []string{
			at(100) + " event=following leader=1 leader_address=a term=2",
			at(4000) + " event=election_start reason=election_timeout term=2 leader=1",
			at(4500) + " event=election_won term=3 votes=2 voters=3"},
			NodeLeader{Known: true}, time.Time{}},
		{"a vote for another starts it", []string{
			at(100) + " event=following leader=1 leader_address=a term=2",
			at(3000) + " event=vote_reply candidate=3 granted=1 reason=ok pre_vote=0 disrupt_leader=0 request_term=3 term=3"},
			NodeLeader{Since: ms(3000)}, ms(5001)},
		{"a pre-vote does not", []string{
			at(100) + " event=following leader=1 leader_address=a term=2",
			at(3000) + " event=vote_reply candidate=3 granted=1 reason=ok pre_vote=1 disrupt_leader=0 request_term=3 term=2"},
			NodeLeader{Known: true}, time.Time{}},
		{"the earliest loss of a span stands, and a later step-down still marks it", []string{
			at(100) + " event=following leader=1 leader_address=a term=2",
			at(3000) + " event=term_bump term=2 new_term=3 from=3",
			at(4000) + " event=step_down reason=no_majority_contact term=3"},
			NodeLeader{Since: ms(3000), NoMajority: true}, ms(3000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker, leadership := trackedLeadership(t)
			for _, record := range tc.records {
				tracker.record(record)
			}
			got := leadership.state()
			if got != tc.want {
				t.Fatalf("state %+v, want %+v", got, tc.want)
			}
			// Scanned from the start of the span the records left.
			from := start
			if !got.Known {
				from = got.Since
			}
			var lostAt time.Time
			for now := from; now.Before(start.Add(time.Minute)); now = now.Add(time.Millisecond) {
				if got.Lost(now, hold) {
					lostAt = now
					break
				}
			}
			if !lostAt.Equal(tc.lostAt) {
				t.Fatalf("lost from %v, want %v", lostAt.Sub(start), tc.lostAt.Sub(start))
			}
		})
	}
}

// The local query stands in for records the process dropped; a record of
// the node's own outranks an answer to a query that began before it.
func TestNodeLeaderQueryAnswers(t *testing.T) {
	t.Run("a leader in the answer ends a span that began before the query", func(t *testing.T) {
		l := newNodeLeadership(start)
		l.answered(ms(100), true, true, true)
		if got := l.state(); !got.Known {
			t.Fatalf("state %+v", got)
		}
	})
	t.Run("an answer to a query begun before the loss does not end it", func(t *testing.T) {
		l := newNodeLeadership(start)
		l.found(ms(10))
		l.lost(ms(500), true)
		l.answered(ms(400), true, true, true)
		if got := l.state(); got.Known || !got.NoMajority {
			t.Fatalf("state %+v", got)
		}
	})
	t.Run("a voter's node that names no leader starts a span at the query", func(t *testing.T) {
		l := newNodeLeadership(start)
		l.found(ms(10))
		l.answered(ms(1000), false, true, true)
		if got := l.state(); got.Known || got.Since != ms(1000) || got.NoMajority {
			t.Fatalf("state %+v", got)
		}
		// A later answer without a leader keeps the span's start.
		l.answered(ms(1500), false, true, true)
		if got := l.state(); got.Since != ms(1000) {
			t.Fatalf("state %+v", got)
		}
	})
	t.Run("an answer to a query begun before the node found its leader does not start one", func(t *testing.T) {
		l := newNodeLeadership(start)
		l.found(ms(1000))
		l.answered(ms(900), false, true, true)
		if got := l.state(); !got.Known {
			t.Fatalf("state %+v", got)
		}
	})
	t.Run("a non-voter is never lost", func(t *testing.T) {
		l := newNodeLeadership(start)
		l.answered(ms(100), false, false, true)
		got := l.state()
		if !got.NonVoter || got.Known || got.Lost(start.Add(time.Hour), time.Second) {
			t.Fatalf("state %+v", got)
		}
		// Promoted to a voter, the same span counts.
		l.answered(ms(200), false, true, true)
		if got := l.state(); got.NonVoter || !got.Lost(start.Add(time.Hour), time.Second) {
			t.Fatalf("state %+v", got)
		}
	})
	t.Run("a query that could not read the role keeps the last one", func(t *testing.T) {
		l := newNodeLeadership(start)
		l.answered(ms(100), false, false, true)
		l.answered(ms(200), false, false, false)
		if got := l.state(); !got.NonVoter {
			t.Fatalf("state %+v", got)
		}
	})
	t.Run("a database without a node always knows a leader", func(t *testing.T) {
		var l *nodeLeadership
		l.lost(start, true)
		l.answered(start, false, true, true)
		if got := l.state(); !got.Known || got.Lost(start.Add(time.Hour), 0) {
			t.Fatalf("state %+v", got)
		}
		if got := (*Database)(nil).NodeLeader(); !got.Known {
			t.Fatalf("state %+v", got)
		}
	})
}

// The hold is one election timeout and never under 2 s (ADR 0109 decision 14).
func TestNodeLeaderHoldPerTier(t *testing.T) {
	for tier, want := range map[storagetier.Tier]time.Duration{
		storagetier.Standard:    2 * time.Second,
		storagetier.SlowStorage: 2 * time.Second,
		"slow-storage@160ms":    2400 * time.Millisecond,
		"slow-storage@200ms":    3 * time.Second,
	} {
		parsed, err := storagetier.Parse(string(tier))
		if err != nil {
			t.Fatal(err)
		}
		if got := NodeLeaderHold(parsed); got != want {
			t.Errorf("%s: hold %s, want %s", tier, got, want)
		}
	}
}
