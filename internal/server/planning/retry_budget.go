package planning

import (
	"sort"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// FreePortRefusals is how many launches refused for a taken host port
// (proto.ErrorEnginePortRefused) a unit gets without charging its retry budget.
// Such a launch started nothing, and each retry avoids the ports every
// earlier attempt was given (their rows keep them reserved), so a few in a
// row are expected on a host where other processes listen in the engine port
// range; the cap stops a host that keeps refusing from being retried forever
// (docs/adr/0029).
const FreePortRefusals = 10

// ChargedAttempts is the part of a unit's failed attempts its retry budget
// counts: all of them except the first FreePortRefusals port refusals, the
// oldest first. The rows themselves all stay; only what the budget charges
// differs.
func ChargedAttempts(attempts []store.Instance) []store.Instance {
	ordered := append([]store.Instance(nil), attempts...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].CreatedAt.Before(ordered[j].CreatedAt) })
	charged := make([]store.Instance, 0, len(ordered))
	free := 0
	for _, inst := range ordered {
		if portRefusal(inst) && free < FreePortRefusals {
			free++
			continue
		}
		charged = append(charged, inst)
	}
	return charged
}

// RetryAtOnce says a unit's newest failed attempt was a port refusal the
// budget does not charge: nothing started, so the retry need not back off.
func RetryAtOnce(attempts []store.Instance) bool {
	if len(attempts) == 0 {
		return false
	}
	newest := NewestAttempt(attempts)
	if !portRefusal(newest) {
		return false
	}
	for _, inst := range ChargedAttempts(attempts) {
		if inst.UUID == newest.UUID {
			return false
		}
	}
	return true
}

// portRefusal says a failed attempt was a launch refused for a taken host
// port, by its code (an older agent's row reads as that code too; see
// store.Instance.Failure).
func portRefusal(inst store.Instance) bool {
	failure := inst.Failure()
	return failure != nil && failure.Code == proto.ErrorEnginePortRefused
}

// FailedStarting says a failure happened while its instance started: it has
// a phase, and the phase is neither serving nor a sleep order. The startup
// sleep prewarm reports the health check phase, so it counts as starting.
func FailedStarting(failure proto.RuntimeFailure) bool {
	return failure.Phase != "" && failure.Phase != proto.PhaseServing && failure.Phase != proto.PhaseSleep
}

// killedStartingAtLimit says a failed attempt was killed for memory while it
// started, under a memory limit its launch snapshot states (ADR 0121,
// amendment of 2026-12-06): the same model, launch and limit are killed at
// the same point again, so a retry only delays the message to raise the
// limit. A kill while serving or in a sleep order depends on load and is
// retried as usual.
func killedStartingAtLimit(inst *store.Instance) bool {
	failure := inst.Failure()
	return failure != nil && failure.Code == proto.ErrorContainerOOMKilled && FailedStarting(*failure) && inst.MemoryLimit() > 0
}
