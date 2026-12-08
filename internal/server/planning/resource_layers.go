package planning

import (
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// SiteResourceDefault is the site's stored default container limit per card
// as the resolver takes it.
func SiteResourceDefault(policy store.ContainerResourcePolicy) deploy.SiteResourceDefault {
	return deploy.SiteResourceDefault{CPUPerCardMillis: policy.CPUPerCardMillis, MemoryPerCardBytes: policy.MemoryPerCardBytes}
}

// ResourceLayers are the layers req's container limits resolve from (ADR
// 0121): the deployment's own, its template snapshot's, and the site
// default.
func (req LaunchRequest) ResourceLayers() deploy.ResourceLayers {
	return resourceLayers(req.Source.Resources, req.Selection, req.SiteResources)
}

// DeploymentResourceLayer is dep's own layer of the container limits, as
// both its launch and its instances' "next start" read it.
func DeploymentResourceLayer(dep *store.Deployment) deploy.ResourceLayer {
	return deploy.ResourceLayer{CPUMillis: dep.CPULimitMillis, MemoryBytes: dep.MemoryLimitBytes}
}

// resourceLayers is the one assembly of the three layers, shared by a
// launch and by NextContainerResources so the two cannot drift apart.
func resourceLayers(own deploy.ResourceLayer, template deploy.CatalogSelection, site deploy.SiteResourceDefault) deploy.ResourceLayers {
	return deploy.ResourceLayers{Deployment: own, Template: template.ResourceLayer(), Site: site}
}

// NextContainerResources is the container limits dep's next container with
// cards cards would start with (ADR 0121 decision 3): the layers a launch
// resolves, read the way a launch reads them. Nil when neither resource
// would be limited, or when the template snapshot cannot be read, which
// would fail the launch too.
func NextContainerResources(dep *store.Deployment, site deploy.SiteResourceDefault, cards int) *proto.ContainerResources {
	template, err := DeploymentTemplate(dep)
	if err != nil {
		return nil
	}
	layers := resourceLayers(DeploymentResourceLayer(dep), template, site)
	return deploy.ResolveContainerResources(layers.Deployment, layers.Template, layers.Site, cards)
}
