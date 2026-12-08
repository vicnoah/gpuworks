package controller

import (
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// recordReservationRefused records that the external resources behind the
// cards launches[index] was planned on could not be reserved, so its
// generation was not written. The refusal is recorded like any other - once
// per window, which is also what re-checks the deployment - and the node is
// passed over: tried after every other candidate of a pool for
// poolRefusalMemory, and the deployment left out of routine node status
// batches for poolSettleBackoff, so a platform that keeps refusing is asked
// again on a backoff, never on every batch. What the platform said is the
// provider's own text: it goes to the log, never into the record's params
// (a provider that needs the record to say more returns a typed error).
// Only a provider.ReservationRefusedError gets here (launchGeneration).
func (c *Controller) recordReservationRefused(dep *store.Deployment, launches []rankLaunch, index int, err error) {
	launch := launches[index]
	gpus := launch.plan.Output.Result.Plan.GPUIndexes
	c.log.Warn("external resource reservation refused", "dep", dep.ID, "node", launch.node.UUID, "gpus", gpus, "err", err)
	var at *rankPlace
	if len(launches) > 1 {
		at = &rankPlace{Rank: index, Node: launch.node}
	}
	now := c.now()
	c.pool.refuse(dep.ID, launch.node.ID, now)
	c.pool.wait(dep.ID, now)
	c.recordRefusal(dep, scheduler.Reason{Code: scheduler.ReasonExternalResourceUnavailable, Params: map[string]any{
		"node": launch.node.DisplayName(), "gpus": append([]int{}, gpus...),
	}}, nil, at)
}
