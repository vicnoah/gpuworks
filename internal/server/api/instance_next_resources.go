package api

import (
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// containerResourcesDTO is a resolved launch's container limits on the wire,
// nil for none.
func containerResourcesDTO(r *proto.ContainerResources) *dto.ContainerResources {
	if !r.Limited() {
		return nil
	}
	return &dto.ContainerResources{CPUMillis: r.CPUMillis, MemoryBytes: r.MemoryBytes, CPUSource: r.CPUSource, MemorySource: r.MemorySource}
}

// fillNextResources sets, on one instance's detail, the limits its next
// container would start with when their values differ from what it runs
// with (ADR
// 0121 decision 3): the deployment, its template snapshot and the site
// default, each read once, resolved for the instance's own cards.
func (a *apiHandlers) fillNextResources(tenant *store.TenantStore, d *dto.Instance, in *store.Instance) {
	dep, err := tenant.Deployment(in.DeploymentID)
	if err != nil {
		return
	}
	next := containerResourcesDTO(planning.NextContainerResources(dep, planning.SiteResourceDefault(a.d.Store.ContainerResourcePolicy()), max(len(d.GPUIndexes), 1)))
	if sameContainerResources(d.Resources, next) {
		return
	}
	d.NextResources, d.NextUnlimited = next, next == nil
}

// sameContainerResources compares what the container gets, not which layer
// it came from.
func sameContainerResources(a, b *dto.ContainerResources) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.CPUMillis == b.CPUMillis && a.MemoryBytes == b.MemoryBytes
}
