package api

import (
	"fmt"
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// benchmarkConflictPolicy reads what a create asks for when the new run
// conflicts with a run not yet finished (ADR 0124 decision 2). No policy is
// refuse, as before the queue; allow_conflict is start. Naming both with
// different meanings is refused rather than guessed.
func benchmarkConflictPolicy(policy string, allowConflict bool) (store.BenchmarkConflictPolicy, error) {
	p := store.BenchmarkConflictPolicy(policy)
	switch {
	case policy == "" && allowConflict:
		return store.BenchmarkConflictStart, nil
	case policy == "":
		return store.BenchmarkConflictRefuse, nil
	case !p.Valid():
		return "", benchmarkParameterError("conflict_policy", fmt.Sprintf("unknown conflict_policy %q", policy))
	case allowConflict && p != store.BenchmarkConflictStart:
		return "", productError(ErrorBenchmarkConflictPolicyAmbiguous, "allow_conflict and conflict_policy ask for different things", map[string]any{"conflict_policy": policy})
	}
	return p, nil
}

// writeBenchmarkConflict refuses a conflicting create. The params carry the
// oldest run holding the new one back (queued, pending or running: the
// texts do not claim its state), the kind of overlap, how many runs it
// conflicts with and the place it would take if it queued, so the client can
// offer to queue; the English fallback stays readable for clients that do
// not. Two server-origin runs keep their own code.
func writeBenchmarkConflict(w http.ResponseWriter, loadOrigin string, conflict *store.BenchmarkConflictError) {
	first := conflict.Standing.Blockers[0]
	position := conflict.Standing.Position
	if conflict.SameOrigin() && loadOrigin == "server" {
		writeProductError(w, http.StatusConflict, ErrorBenchmarkServerActive,
			fmt.Sprintf("a server benchmark has not finished yet (run %d)", first.RunID),
			map[string]any{"run_id": first.RunID, "run_name": first.RunName, "queue_position": position})
		return
	}
	writeProductError(w, http.StatusConflict, ErrorBenchmarkRunConflict,
		fmt.Sprintf("benchmark conflicts with run %d, which has not finished", first.RunID),
		map[string]any{"run_id": first.RunID, "run_name": first.RunName, "kind": first.Kind, "count": conflict.Conflicts, "queue_position": position})
}
