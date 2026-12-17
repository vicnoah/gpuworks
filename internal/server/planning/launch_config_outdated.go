package planning

import (
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// LaunchConfigOutdated reports whether an instance runs a configuration
// older than its deployment's (ADR 0128 decision 2). An instance's desired
// state is resolved when it is created and never resolved from the
// deployment again, so one created before the deployment's launch
// configuration last changed still runs the earlier one: asleep, failed and
// retried in place alike. One being retired is already on its way out and
// does not count, nor does a stopped one: in an active deployment a stopped
// row is a retired one whose agent confirmed the container gone, which the
// controller deletes next (settleRetiring), and a stopped deployment has
// none (ADR 0128 decision 2, 2026-12-09 amendment; GWKS-881). This is the
// measure the rolling restart uses for a generation from before its
// request.
func LaunchConfigOutdated(dep *store.Deployment, inst *store.Instance) bool {
	if dep == nil || inst == nil || dep.LaunchConfigChangedAt == nil {
		return false
	}
	switch inst.State {
	case proto.InstDraining, proto.InstPendingRemoval, proto.InstRemoving, proto.InstStopped:
		return false
	}
	return inst.CreatedAt.Before(*dep.LaunchConfigChangedAt)
}

// OutdatedInstances counts a deployment's instances that run an earlier
// configuration (LaunchConfigOutdated).
func OutdatedInstances(dep *store.Deployment, insts []store.Instance) int {
	n := 0
	for i := range insts {
		if LaunchConfigOutdated(dep, &insts[i]) {
			n++
		}
	}
	return n
}
