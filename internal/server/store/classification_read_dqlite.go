//go:build linux && dqlite

package store

// classificationReadUnanswered reports a replicated database answer that
// left a classification read unobserved; see StartupClassificationUnanswered.
func classificationReadUnanswered(err error) bool {
	return StartupClassificationUnanswered.Unanswered(err)
}
