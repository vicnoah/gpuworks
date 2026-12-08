package controller

import (
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// nodeCaps is what node's agent announced, as the hub knows it; nil when it
// is not connected.
func (c *Controller) nodeCaps(node *store.Node) []string {
	if node == nil {
		return nil
	}
	if hub, ok := c.hub.(interface{ NodeCaps(string) []string }); ok {
		return hub.NodeCaps(node.UUID)
	}
	return nil
}

// nodeResourceLimitsUnavailable is why node's agent cannot enforce container
// limits, as the hub knows it; empty when it can or the hub does not say.
func (c *Controller) nodeResourceLimitsUnavailable(node *store.Node) string {
	if node == nil {
		return ""
	}
	if hub, ok := c.hub.(interface{ ResourceLimitsUnavailable(string) string }); ok {
		return hub.ResourceLimitsUnavailable(node.UUID)
	}
	return ""
}

// translatesServedName is planning.TranslatesServedName for node's agent, as
// the hub knows it.
func (c *Controller) translatesServedName(node *store.Node) bool {
	if node == nil {
		return false
	}
	return planning.TranslatesServedName(node.RuntimeDriver, c.nodeCaps(node))
}
