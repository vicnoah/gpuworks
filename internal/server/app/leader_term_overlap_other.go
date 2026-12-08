//go:build !linux || !dqlite

package app

import "time"

// leaderTermOverlap is zero without the cluster runtime: the whole Run is one
// term, and no other member holds one.
func leaderTermOverlap() time.Duration { return 0 }
