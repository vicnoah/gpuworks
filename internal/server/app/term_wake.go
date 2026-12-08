package app

import (
	"sync/atomic"

	"gpuworks.ai/gpuworks/internal/server/automation"
)

// termWake hands the wake demand of the gateway and of the placement waits
// to the scheduling automation of the leadership term that runs now. It is
// given to both once per generation, so the gateway holds a request for a
// sleeping deployment whether or not a term runs: between terms nothing is
// told, and the next term's first pass finds the request among the held ones
// (residencyAdapter.Waiters) and wakes its deployment.
type termWake struct {
	current atomic.Pointer[automation.Evaluator]
}

// demand tells the running term's automation that deploymentID is wanted.
func (w *termWake) demand(deploymentID uint) {
	if e := w.current.Load(); e != nil {
		e.Demand(deploymentID)
	}
}

// serve makes e the automation demand reaches until the returned func ends
// its term.
func (w *termWake) serve(e *automation.Evaluator) (end func()) {
	w.current.Store(e)
	return func() { w.current.CompareAndSwap(e, nil) }
}
