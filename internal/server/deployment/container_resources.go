package deployment

import (
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// RequestResourceLayer is the deployment's own layer of the container limits
// a request states (ADR 0121); absent states none, and both inherit.
func RequestResourceLayer(req *dto.DeployRequest) deploy.ResourceLayer {
	if req == nil || req.ContainerResources == nil {
		return deploy.ResourceLayer{}
	}
	return deploy.ResourceLayer{CPUMillis: req.ContainerResources.CPUMillis, MemoryBytes: req.ContainerResources.MemoryBytes}
}

// ValidateContainerResources gives evaluation, create and edit the same rule
// for a deployment's own limits: 0, -1 or a positive amount
// (CONTAINER_LIMIT_INVALID).
func ValidateContainerResources(req *dto.DeployRequest) error {
	return deploy.ValidateResourceLayer(RequestResourceLayer(req))
}

// KeepStoredContainerResources makes an edit, or the preview of one, that
// does not state container_resources keep the deployment's own: a client that
// does not know the field (the console before it shows it) must not clear a
// limit by leaving it out. Stating it, zeros included, replaces it.
func KeepStoredContainerResources(req *dto.DeployRequest, stored *store.Deployment) {
	if req == nil || req.ContainerResources != nil || stored == nil {
		return
	}
	if stored.CPULimitMillis == 0 && stored.MemoryLimitBytes == 0 {
		return
	}
	req.ContainerResources = &dto.ContainerResourcesRequest{CPUMillis: stored.CPULimitMillis, MemoryBytes: stored.MemoryLimitBytes}
}
