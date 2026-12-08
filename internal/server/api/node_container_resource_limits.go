package api

import (
	"slices"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The states of a node's container limit enforcement.
const (
	containerLimitsSupported   = "supported"
	containerLimitsUnsupported = "unsupported"
	containerLimitsUnknown     = "unknown"
)

// nodeContainerResourceLimits is whether a node can enforce container limits,
// from what its live session advertised: the capability, else the reason its
// agent gave with the node's runtime, else an agent too old to say. An
// offline node is unknown: the scheduler places nothing on it, and its next
// hello says again.
func nodeContainerResourceLimits(online bool, caps []string, unavailable, runtime string) *dto.NodeContainerResourceLimits {
	switch {
	case !online:
		return &dto.NodeContainerResourceLimits{Status: containerLimitsUnknown}
	case slices.Contains(caps, proto.CapLaunchResourceLimits):
		return &dto.NodeContainerResourceLimits{Status: containerLimitsSupported}
	case unavailable != "":
		return &dto.NodeContainerResourceLimits{Status: containerLimitsUnsupported, Code: unavailable,
			Params: &dto.NodeContainerResourceLimitsParams{Runtime: runtime}}
	}
	return &dto.NodeContainerResourceLimits{Status: containerLimitsUnsupported, Code: messages.ErrorAgentUpgradeRequired}
}

// fillNodeContainerResourceLimits sets each node's container limit
// enforcement; without a hub every node is unknown.
func (a *apiHandlers) fillNodeContainerResourceLimits(out []dto.Node) {
	for i := range out {
		online := out[i].State == store.NodeStateOnline && a.d.NodeCaps != nil
		var caps []string
		var unavailable string
		if online {
			caps = a.d.NodeCaps(out[i].UUID)
			if a.d.NodeRuntime != nil {
				unavailable = a.d.NodeRuntime.ResourceLimitsUnavailable(out[i].UUID)
			}
		}
		out[i].ContainerResourceLimits = nodeContainerResourceLimits(online, caps, unavailable, out[i].RuntimeDriver)
	}
}
