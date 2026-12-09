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

// termDrainLimit is how long a lost term is waited for before the loss is
// recorded (ADR 0109 decision 2, step 1 of the leadership handler), on the
// standard tier. A term that has not returned by then still has to return
// before the next term starts.
const termDrainLimit = 5 * time.Second

// termReturnMargin is how long a leader-only worker is given to return once
// the calls of its ended term have ended (leaderterm.Current's grace). A
// worker that is itself looking for the database leader then returns only
// after the database client's backoff, up to 1 s (cluster's
// transactionSQLConnector waits the client out when its caller's context
// ends), so the margin is that and a second more.
const termReturnMargin = databaseClientBackoffCap + time.Second

// databaseClientBackoffCap is the go-dqlite client's longest sleep between
// two attempts to find the leader (its default, which the cluster keeps).
const databaseClientBackoffCap = time.Second

// termDrainLimitFor is termDrainLimit on tier: stretched with the tier, and
// never shorter than the final-write limit and the return margin together.
// A worker waiting on the database when its term ends is let go when the
// term's calls end, the final-write limit after the term (App.terms), and
// so returns within the drain limit; on slow-storage, whose final-write
// limit is the membership grant timeout, that makes the drain limit 7 s.
func termDrainLimitFor(tier storagetier.Tier) time.Duration {
	return max(tier.Stretch(termDrainLimit), termFinalWriteFor(tier)+termReturnMargin)
}
