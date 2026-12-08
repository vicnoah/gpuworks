package storagetier

import "time"

// A tier covers a stall of a member's database (a log write, or its main loop
// running late) when its election timeout is at least StallMargin times the
// stall: a stall past the election timeout risks the leadership (a leader that
// hears from no majority within it steps down, and members on shared storage
// tend to stall together), and a 30-second measurement does not see the
// rarer, longer stalls. The same rule chooses the tier an installation
// recommends and decides when a running member warns (docs/adr/0125-storage-stalls-against-the-election-timeout.md).
const (
	stallMarginNum = 125
	stallMarginDen = 100
)

// LatencyStep keeps a recommended latency a round number.
const LatencyStep = 10 * time.Millisecond

// Covers reports whether t's election timeout covers a stall this long with
// the margin.
func (t Tier) Covers(stall time.Duration) bool { return coversAt(t.NetworkLatency(), stall) }

func coversAt(latency, stall time.Duration) bool {
	return int64(ElectionTimeoutFor(latency))*stallMarginDen >= int64(stall)*stallMarginNum
}

// StallThreshold is the longest stall t covers: its election timeout divided
// by the margin.
func (t Tier) StallThreshold() time.Duration {
	return time.Duration(int64(t.ElectionTimeout()) * stallMarginDen / stallMarginNum)
}

// LongestCoveredStall is the longest stall any tier covers (2.4 s).
func LongestCoveredStall() time.Duration {
	return time.Duration(int64(ElectionTimeoutFor(MaxLatency)) * stallMarginDen / stallMarginNum)
}

// ForLongestStall is the tier recommended for storage whose longest stall is
// this long: slow-storage at the smallest latency, in LatencyStep steps from
// its own, that covers it. False when none up to MaxLatency does.
func ForLongestStall(stall time.Duration) (Tier, bool) {
	for latency := profiles[SlowStorage].latency; latency <= MaxLatency; latency += LatencyStep {
		if coversAt(latency, stall) {
			tier, err := SlowStorage.WithLatency(latency)
			return tier, err == nil
		}
	}
	return "", false
}

// RollingSteps are the timings to go through, restarting one member at a
// time at each, to bring a cluster from one timing to a slower one: each is
// the slowest latency in whole LatencyStep units that runs beside the one
// before it, and the last is the target. Nil when to is not slower than from.
func RollingSteps(from, to Tier) []Tier {
	if !to.Slower(from) {
		return nil
	}
	var steps []Tier
	at := from
	for {
		if at.RollsWith(to) {
			return append(steps, to)
		}
		next := at
		for latency := at.NetworkLatency() + LatencyStep; latency < to.NetworkLatency(); latency += LatencyStep {
			tier, err := SlowStorage.WithLatency(latency)
			if err != nil || !at.RollsWith(tier) {
				break
			}
			next = tier
		}
		if next == at { // no step forward rolls: give the target alone
			return append(steps, to)
		}
		steps = append(steps, next)
		at = next
	}
}

// ForMembers is the tier a cluster needs when its members stalled for at most
// longest: every member runs one tier, so it is the tier that covers the
// longest stall any member measured, reached from running, the fastest tier
// a member runs, in RollingSteps. A tier a member already records and has
// not yet restarted into (recorded) is not undone: when one is slower, it is
// the tier. false when no tier covers longest.
func ForMembers(running []Tier, longest time.Duration, recorded ...Tier) (Tier, []Tier, bool) {
	to, ok := ForLongestStall(longest)
	if !ok {
		return "", nil, false
	}
	for _, tier := range recorded {
		if tier.Slower(to) {
			to = tier
		}
	}
	var from Tier
	for _, tier := range running {
		if from == "" || from.Slower(tier) {
			from = tier
		}
	}
	if from == "" || !to.Slower(from) {
		return to, []Tier{to}, true
	}
	return to, RollingSteps(from, to), true
}
