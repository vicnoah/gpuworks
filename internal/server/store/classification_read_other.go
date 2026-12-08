//go:build !linux || !dqlite

package store

// classificationReadUnanswered is false without the replicated database: a
// local SQLite read waits out its own busy answers with busy_timeout.
func classificationReadUnanswered(error) bool { return false }
