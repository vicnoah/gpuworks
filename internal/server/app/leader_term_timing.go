package app

import (
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// termFinalWrite bounds the last write a leader-only worker makes when its
// term ends (the card health records, the batch checkpoint), on the standard
// tier: a leader cut off from its database must still end the term.
const termFinalWrite = 3 * time.Second

// termFinalWriteFor is termFinalWrite on tier: stretched with the tier's
// latency, as every timing of the leadership term is (ADR 0109 decision 2,
// the leadership term runner), and on slow-storage never shorter than the
// membership grant timeout: one slow commit on shared slow storage takes
// that long, and a final write cut shorter would give it up every time the
// storage is slow. It lives apart from leaderTermTiming because that file
// builds only with dqlite, while the card health and batch wiring do not.
func termFinalWriteFor(tier storagetier.Tier) time.Duration {
	limit := tier.Stretch(termFinalWrite)
	if tier.Base() == storagetier.SlowStorage {
		limit = max(limit, store.ClusterMembershipGrantTimeout)
	}
	return limit
}
