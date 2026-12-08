package estimate

import "testing"

// Amazon Ergo's DP2 x TP4 recipe on 8x H200 held 82.4 GiB per card (measured,
// draft model included); the whole checkpoint over TP4 would be 145.8 GiB.
func TestExpertParallelReplicaWeightBytes(t *testing.T) {
	const gib = int64(1) << 30
	ergo := int64(626100593969)
	perCard := ExpertParallelReplicaWeightBytes(ergo, 2) / 4
	if perCard < 75*gib || perCard > 85*gib {
		t.Fatalf("Ergo DP2 x TP4 per card = %.1f GiB, want near the measured 82.4 GiB", float64(perCard)/float64(gib))
	}
	for _, tc := range []struct {
		weight   int64
		replicas int
		want     int64
	}{
		{weight: 100 * gib, replicas: 0, want: 100 * gib},
		{weight: 100 * gib, replicas: 1, want: 100 * gib},
		// 10 GiB of non-expert weight whole, 90 GiB of experts halved.
		{weight: 100 * gib, replicas: 2, want: 55 * gib},
		{weight: 100 * gib, replicas: 4, want: 10*gib + 90*gib/4},
		{weight: 0, replicas: 4, want: 0},
	} {
		if got := ExpertParallelReplicaWeightBytes(tc.weight, tc.replicas); got != tc.want {
			t.Errorf("ExpertParallelReplicaWeightBytes(%d, %d) = %d, want %d", tc.weight, tc.replicas, got, tc.want)
		}
	}
}
