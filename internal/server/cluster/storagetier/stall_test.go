package storagetier

import (
	"reflect"
	"testing"
	"time"
)

// A tier covers a stall when its election timeout is at least 1.25 times the
// stall: slow-storage at the smallest latency, in 10 ms steps from its own
// 50 ms, that does (docs/adr/0125-storage-stalls-against-the-election-timeout.md,
// decision 1).
func TestForLongestStallCoversTheStallWithTheMargin(t *testing.T) {
	ms := func(f float64) time.Duration { return time.Duration(f * float64(time.Millisecond)) }
	for _, tc := range []struct {
		stall time.Duration
		want  Tier
		ok    bool
	}{
		{0, SlowStorage, true},
		{ms(600), SlowStorage, true},
		{ms(600.1), "slow-storage@60ms", true},
		{ms(1853), "slow-storage@160ms", true},
		{ms(1900), "slow-storage@160ms", true},
		{ms(2250), "slow-storage@190ms", true},
		{ms(2254), "slow-storage@190ms", true},
		{ms(2400), "slow-storage@200ms", true},
		{ms(2400.1), "", false},
		{ms(2543), "", false},
	} {
		got, ok := ForLongestStall(tc.stall)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ForLongestStall(%s) = %q, %v; want %q, %v", tc.stall, got, ok, tc.want, tc.ok)
		}
	}
	if LongestCoveredStall() != 2400*time.Millisecond {
		t.Fatalf("LongestCoveredStall = %s, want 2.4s", LongestCoveredStall())
	}
}

// The run-time threshold is the same rule: a stall is over a tier when that
// tier would not be recommended for it.
func TestCoversIsTheRecommendationRule(t *testing.T) {
	for _, tc := range []struct {
		tier  Tier
		stall time.Duration
		want  bool
	}{
		{SlowStorage, 600 * time.Millisecond, true},
		{SlowStorage, 601 * time.Millisecond, false},
		{Standard, 120 * time.Millisecond, true},
		{Standard, 121 * time.Millisecond, false},
		{"slow-storage@160ms", 1920 * time.Millisecond, true},
		{"slow-storage@160ms", 1921 * time.Millisecond, false},
	} {
		if got := tc.tier.Covers(tc.stall); got != tc.want {
			t.Errorf("%s.Covers(%s) = %v, want %v", tc.tier, tc.stall, got, tc.want)
		}
	}
	if got := SlowStorage.StallThreshold(); got != 600*time.Millisecond {
		t.Fatalf("slow-storage threshold %s, want 600ms", got)
	}
}

// Rolling steps go member by member: each step is the slowest 10 ms latency
// the previous timing can run beside, until the target.
func TestRollingStepsReachTheTargetInStepsThatRollTogether(t *testing.T) {
	for _, tc := range []struct {
		from, to Tier
		want     []Tier
	}{
		{SlowStorage, "slow-storage@190ms", []Tier{"slow-storage@160ms", "slow-storage@190ms"}},
		{SlowStorage, "slow-storage@160ms", []Tier{"slow-storage@160ms"}},
		{SlowStorage, "slow-storage@200ms", []Tier{"slow-storage@160ms", "slow-storage@200ms"}},
		{Standard, "slow-storage@190ms", []Tier{"slow-storage@30ms", "slow-storage@100ms", "slow-storage@190ms"}},
		{"slow-storage@160ms", "slow-storage@190ms", []Tier{"slow-storage@190ms"}},
		{"slow-storage@190ms", "slow-storage@160ms", nil},
		{SlowStorage, SlowStorage, nil},
	} {
		got := RollingSteps(tc.from, tc.to)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("RollingSteps(%s, %s) = %v, want %v", tc.from, tc.to, got, tc.want)
			continue
		}
		prev := tc.from
		for _, step := range got {
			if !prev.RollsWith(step) {
				t.Errorf("RollingSteps(%s, %s): %s does not roll with %s", tc.from, tc.to, prev, step)
			}
			prev = step
		}
	}
}

// The cluster needs the tier that covers the longest stall any member
// measured, reached from the fastest tier a member runs.
func TestForMembersCoversTheLongestStallFromTheFastestTier(t *testing.T) {
	at := func(ms int) Tier {
		tier, err := SlowStorage.WithLatency(time.Duration(ms) * time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		return tier
	}
	to, steps, ok := ForMembers([]Tier{SlowStorage, Standard}, 1900*time.Millisecond)
	if !ok || to != at(160) || !reflect.DeepEqual(steps, []Tier{at(30), at(100), at(160)}) {
		t.Fatalf("from standard: %s %v %v", to, steps, ok)
	}
	to, steps, ok = ForMembers([]Tier{SlowStorage}, 2252*time.Millisecond)
	if !ok || to != at(190) || !reflect.DeepEqual(steps, []Tier{at(160), at(190)}) {
		t.Fatalf("from slow-storage: %s %v %v", to, steps, ok)
	}
	if to, steps, ok = ForMembers([]Tier{SlowStorage}, 2543*time.Millisecond); ok || to != "" || steps != nil {
		t.Fatalf("too long: %s %v %v", to, steps, ok)
	}
	// A member that already records a slower tier is not sent back: the
	// recorded tier is the target. A faster recorded tier changes nothing.
	to, steps, ok = ForMembers([]Tier{SlowStorage}, 1700*time.Millisecond, at(160))
	if !ok || to != at(160) || !reflect.DeepEqual(steps, []Tier{at(160)}) {
		t.Fatalf("recorded slower: %s %v %v", to, steps, ok)
	}
	to, steps, ok = ForMembers([]Tier{SlowStorage}, 2252*time.Millisecond, at(160))
	if !ok || to != at(190) || !reflect.DeepEqual(steps, []Tier{at(160), at(190)}) {
		t.Fatalf("recorded faster: %s %v %v", to, steps, ok)
	}
	// Members whose running tier is unknown: the tier alone.
	if to, steps, ok = ForMembers(nil, 1900*time.Millisecond); !ok || !reflect.DeepEqual(steps, []Tier{to}) {
		t.Fatalf("no running tier: %s %v %v", to, steps, ok)
	}
}
