package controller

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

type modelSyncRun struct {
	transferID string
	cancel     context.CancelFunc
	// automatic marks a copy whose source the controller chose itself. Its
	// failure is no one's recorded choice, so the model falls back to the
	// public download rather than waiting on an operator's retry.
	automatic bool
	// canceled is set by an operator's cancel before it cancels the copy: the
	// copy's own error is then that cancel, not a failure to fall back from,
	// and cancelModelSync records the outcome.
	canceled atomic.Bool
	// adopted marks a run that adopted a receiver already running on the
	// target instead of starting one. Its confirmation waits while the
	// receiver's bytes move (expireModelSyncConfirmation).
	adopted bool
}

// modelSyncRuns are the peer model syncs this controller runs, by model file
// key. byKey is read and written only under mu; some steps read it, write the
// store and update it as one, so they hold mu across the store write. Its
// zero value is ready to use.
type modelSyncRuns struct {
	mu    sync.Mutex
	byKey map[string]*modelSyncRun
	// orphanSince is when this term first saw a syncing row that no run
	// drives, whose target was online and whose source was not, by key: the
	// row waits for its source until modelSyncTakeoverGrace after that
	// (modelsync_takeover.go). An entry goes when the row is taken over or
	// stops waiting.
	orphanSince map[string]time.Time
	// awaited are the UUIDs of the nodes whose return lets a takeover pass
	// act on a row it had to leave: the offline target or source of a
	// syncing row that no run drives, as the last pass found them. The
	// routing tick queues a pass only when a node event names one of them
	// (flushEventRoutes), so a fleet reconnecting costs no reads.
	awaited map[string]struct{}
	// ended is set when the term that owns these runs ends (cancelAll) and
	// cleared when the next one begins (reset). An operator's start does not
	// carry the term's context, so this is what keeps it from registering a
	// run in a term that has ended.
	ended bool
}

// setAwaited replaces the nodes the takeover passes wait for.
func (r *modelSyncRuns) setAwaited(nodes map[string]struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.awaited = nodes
}

// awaitsAny reports whether a takeover pass waits for one of nodes.
func (r *modelSyncRuns) awaitsAny(nodes []string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, uuid := range nodes {
		if _, ok := r.awaited[uuid]; ok {
			return true
		}
	}
	return false
}

// waitingSince records now as the time key started waiting for its source,
// unless it already waits, and returns when it started.
func (r *modelSyncRuns) waitingSince(key string, now time.Time) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if since, ok := r.orphanSince[key]; ok {
		return since
	}
	if r.orphanSince == nil {
		r.orphanSince = map[string]time.Time{}
	}
	r.orphanSince[key] = now
	return now
}

// stopWaiting forgets that key waited for its source.
func (r *modelSyncRuns) stopWaiting(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.orphanSince, key)
}

// put registers run under key. The caller holds mu.
func (r *modelSyncRuns) put(key string, run *modelSyncRun) {
	if r.byKey == nil {
		r.byKey = map[string]*modelSyncRun{}
	}
	r.byKey[key] = run
}

// current is the run registered under key, nil when there is none.
func (r *modelSyncRuns) current(key string) *modelSyncRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byKey[key]
}

// cancelAll ends every run when the term that started them ends. It also
// forgets them, including a run that only waits for its target's report:
// that run's confirmation timer checks that it is still registered, so an
// ended term writes nothing about a copy that the next term, possibly on
// another member, has taken over under the same transfer id. The copy
// goroutines still in flight find their run gone, and their own cleanup has
// nothing left to remove.
func (r *modelSyncRuns) cancelAll() {
	r.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(r.byKey))
	for _, run := range r.byKey {
		cancels = append(cancels, run.cancel)
	}
	r.byKey = map[string]*modelSyncRun{}
	r.ended = true
	r.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}
