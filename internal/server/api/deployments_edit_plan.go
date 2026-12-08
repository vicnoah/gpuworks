package api

import (
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// deploymentEditPlan reads what the edit plan is judged from and asks
// deployment.EditPlan for it. A stopped deployment has no instances to read.
func (a *apiHandlers) deploymentEditPlan(dep, next *store.Deployment, changes []dto.DeploymentChange, revision string) (dto.DeploymentEditPlan, error) {
	in := deployment.EditPlanInput{Deployment: dep, Changes: changes, Revision: revision, Reshape: deployment.PartitionReshaped(dep, next)}
	if dep.State != store.DeployStopped {
		insts, err := a.d.Store.InstancesForDeployment(dep.ID)
		if err != nil {
			return dto.DeploymentEditPlan{}, err
		}
		in.Instances = insts
	}
	in.Match = func() (planning.UnitMatch, error) { return a.deploymentUnitMatch(dep, in.Instances) }
	return deployment.EditPlan(in)
}
