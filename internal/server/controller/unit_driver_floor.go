package controller

import (
	"fmt"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// unitDriverFloor is the driver floor of a deployment's image for one
// reconcile pass (ADR 0019, 2026-12-02 amendment): read on first use - only
// when a unit needs a node - and at most once per pass.
type unitDriverFloor struct {
	read  bool
	floor *deploy.DriverFloor
	err   error
	// recovery is the refusal of the held node a recovery in place could
	// not use for its driver: the pool that follows does not see that node
	// (it takes no new replica), so with no candidate it says this instead
	// of an anonymous count.
	recovery *scheduler.Reason
}

// driverFloor is the deployment's image floor for this pass.
func (c *Controller) driverFloor(deployment *unitDeployment) (*deploy.DriverFloor, error) {
	f := &deployment.driverFloor
	if !f.read {
		f.read = true
		f.floor, f.err = planning.LoadImageDriverFloor(c.store, deployment.dep.Image)
		if f.err != nil {
			f.err = fmt.Errorf("deployment %d image %s driver floor: %w", deployment.dep.ID, deployment.dep.Image, f.err)
		}
	}
	return f.floor, f.err
}

// hardDriverRefusal is why node cannot run the platform's own image the
// deployment runs, nil when it can or the image is not the platform's: a
// rank an operator named on a node below a user image's floor still runs
// there (advisory). A floor that cannot be read refuses nothing and is
// logged; the create, the edit and the pool already judged it.
func (c *Controller) hardDriverRefusal(deployment *unitDeployment, node *store.Node) *scheduler.Reason {
	floor, err := c.driverFloor(deployment)
	if err != nil {
		c.log.Warn("deployment image driver floor", "dep", deployment.dep.ID, "err", err)
		return nil
	}
	if floor == nil || !floor.Hard {
		return nil
	}
	return planning.DriverFloorRefusal(floor, node)
}
