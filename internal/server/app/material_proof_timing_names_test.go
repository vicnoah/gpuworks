//go:build linux && dqlite

package app

import "gpuworks.ai/gpuworks/internal/server/cluster/storagetier"

// The standard tier's proof timing, under the names the worker's tests used
// while it was the only timing. A worker built by newMaterialEligibility runs
// at it until setProofTiming says otherwise.
var (
	materialEligibilityWindow = materialProofTimingFor(storagetier.Standard).window()
	materialUnconfirmedLimit  = materialProofTimingFor(storagetier.Standard).unconfirmedLimit()
	materialIdleReproofRest   = materialProofTimingFor(storagetier.Standard).cadence()
)
