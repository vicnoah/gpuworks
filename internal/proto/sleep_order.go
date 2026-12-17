package proto

import "time"

// SleepOrderTimeout bounds one sleep or wake order the agent sends its
// engine. A wait-mode sleep finishes the requests in flight first and an L2
// wake reads the weights back from disk, so this is generous; the 2026-08
// evaluation measured a 756 GB model's L2 wake at ~5 min native and ~7 min
// under udocker.
//
// It is also how long the server waits for a wake to land: past it the agent
// has given the order up, or never got it, so the wake counts as failed and
// no longer holds back a sleep of the instance (ADR 0059, 2026-12-09
// amendment).
const SleepOrderTimeout = 10 * time.Minute
