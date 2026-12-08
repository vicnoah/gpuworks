package planning

import (
	"sort"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Unrecovered are the failed attempts of a unit key whose replica has not
// been started again, newest failure first. Recreating such a replica on the
// node it failed on recovers it in place, which is not new scheduling: a
// scheduling hold does not stop it (store.Node.RecoversReplicas).
//
// Which launch replaced which failure is not recorded; it is derived. Every
// leader launched for the key after a failure replaces one failure, the
// earliest not yet replaced, and a failed attempt is such a leader too, the
// retry of the one before it. A launch replaces nothing that failed after
// it was made, so a replica that kept running while another failed is not
// taken for its recovery. attempts are the key's failed leaders
// (UnitMatch.Failed), insts the deployment's instances; a failed row that is
// not one of attempts any more (LeftAttempts) replaces nothing. A failure's
// time is when its row became failed (failedAt), which no later write to the
// row moves. It reads nothing.
func Unrecovered(key string, attempts, insts []store.Instance) []store.Instance {
	failures := append([]store.Instance(nil), attempts...)
	sort.SliceStable(failures, func(a, b int) bool { return failedAt(failures[a]).Before(failedAt(failures[b])) })
	attempt := make(map[string]bool, len(attempts))
	for _, inst := range attempts {
		attempt[inst.UUID] = true
	}
	var launches []store.Instance
	for _, inst := range insts {
		if inst.Headless || inst.State == proto.InstFailed && !attempt[inst.UUID] {
			continue
		}
		if ReadScheduleRecord(inst.ScheduleExpl).UnitRecord().Key == key {
			launches = append(launches, inst)
		}
	}
	sort.SliceStable(launches, func(a, b int) bool { return launches[a].CreatedAt.Before(launches[b].CreatedAt) })
	replaced := make([]bool, len(failures))
	for _, launch := range launches {
		for i := range failures {
			if replaced[i] || failures[i].UUID == launch.UUID {
				continue
			}
			if !launch.CreatedAt.After(failedAt(failures[i])) {
				break // failures are in time order: none after this one is replaced either
			}
			replaced[i] = true
			break
		}
	}
	var out []store.Instance
	for i := len(failures) - 1; i >= 0; i-- {
		if !replaced[i] {
			out = append(out, failures[i])
		}
	}
	return out
}

// UnitAttempts is a unit's retry budget: how many failed attempts it is
// charged (ChargedAttempts) before the controller gives it up. It is the
// controller's default; a test harness may lower it.
const UnitAttempts = 3

// AttemptsExhausted says a unit's failed attempts spent its retry budget of
// maxAttempts: the controller gives the unit up, launches it no more and so
// recovers none of its failures until an operator retries it. An attempt
// killed for memory at its limit while it started spends the whole budget
// (killedStartingAtLimit).
func AttemptsExhausted(attempts []store.Instance, maxAttempts int) bool {
	charged := ChargedAttempts(attempts)
	for i := range charged {
		if killedStartingAtLimit(&charged[i]) {
			return true
		}
	}
	return len(charged) >= maxAttempts
}

// Recoverable are the failed attempts of a unit key the controller may
// still recover, newest failure first: none once the key's retry budget is
// spent (AttemptsExhausted), otherwise those no later launch replaced
// (Unrecovered). The controller starts each again on the node it failed on
// when that node may take it (the controller's recoverInPlace and
// takesUnit), which a scheduling hold does not stop. attempts are the key's failed leaders once the attempts
// the deployment left behind are retired (UnitMatch.KeptAttempts), insts
// the deployment's instances. It reads nothing.
func Recoverable(key string, attempts, insts []store.Instance, maxAttempts int) []store.Instance {
	if AttemptsExhausted(attempts, maxAttempts) {
		return nil
	}
	return Unrecovered(key, attempts, insts)
}

// failedAt is when a failed attempt failed: the time its row recorded
// (store.Instance.FailedAt), or for a row that failed before that was
// recorded, its last update.
func failedAt(inst store.Instance) time.Time {
	if inst.FailedAt != nil {
		return *inst.FailedAt
	}
	return inst.UpdatedAt
}

// LeftAttempts are the failed attempts whose replica the deployment no longer
// has. A key keeps at most as many unrecovered failures (Unrecovered) as it
// has replicas waiting for an instance: a scale-down took the replicas of
// the rest, and a replica added again later is new scheduling, not their
// recovery. The oldest failures beyond that count are left behind, and with
// each the failures only it had replaced, which would read as unrecovered
// once it is gone. Like the spent attempts of a unit the placement no longer
// has (UnitMatch.Stale) they are retired; the key's other failures stay its
// spent attempts. insts are the deployment's instances. It reads nothing.
func LeftAttempts(match UnitMatch, insts []store.Instance) []store.Instance {
	waiting := map[string]int{}
	for _, slot := range match.Slots {
		if slot.Inst == nil {
			waiting[slot.Key]++
		}
	}
	keys := make([]string, 0, len(match.Failed))
	for key, failures := range match.Failed {
		if len(failures) > waiting[key] {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var out []store.Instance
	for _, key := range keys {
		kept := match.Failed[key]
		for {
			unrecovered := Unrecovered(key, kept, insts)
			if len(unrecovered) <= waiting[key] {
				break
			}
			oldest := unrecovered[len(unrecovered)-1]
			out = append(out, oldest)
			kept = withoutInstance(kept, oldest.UUID)
		}
	}
	return out
}

// KeptAttempts is the match without the failed attempts it leaves behind
// (LeftAttempts), and those attempts: what a reconcile pass recovers from
// once it has retired them.
func (m UnitMatch) KeptAttempts(insts []store.Instance) (UnitMatch, []store.Instance) {
	left := LeftAttempts(m, insts)
	return m.WithoutAttempts(left), left
}

// WithoutAttempts is the match with rows no longer counted among the failed
// attempts of their keys; the match itself is left as it is.
func (m UnitMatch) WithoutAttempts(rows []store.Instance) UnitMatch {
	if len(rows) == 0 {
		return m
	}
	failed := make(map[string][]store.Instance, len(m.Failed))
	for key, attempts := range m.Failed {
		for _, row := range rows {
			attempts = withoutInstance(attempts, row.UUID)
		}
		if len(attempts) > 0 {
			failed[key] = attempts
		}
	}
	m.Failed = failed
	return m
}

// withoutInstance is rows without the one whose UUID is uuid, as a new slice.
func withoutInstance(rows []store.Instance, uuid string) []store.Instance {
	out := make([]store.Instance, 0, len(rows))
	for _, row := range rows {
		if row.UUID != uuid {
			out = append(out, row)
		}
	}
	return out
}
