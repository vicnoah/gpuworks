package app

import (
	"context"

	"gpuworks.ai/gpuworks/internal/agent/conn"
)

// HelloInventory is what the node holds and what its runtime can do, for the
// connection handshake (conn.HelloInventory): the engine's validated
// content-addressed asset cache, the managed directory groups
// (proto.Hello.ManagedDirGroups), and whether the runtime enforces container
// limits, without coupling conn to engine internals. Without an engine the
// node can hold no managed directory and runs no container, so it reports
// neither.
func (n *NodeRuntime) HelloInventory() conn.Inventory {
	if n.engine == nil {
		return conn.Inventory{}
	}
	return conn.Inventory{
		AssetDigests: n.engine.CachedRuntimeAssetDigests(), ManagedDirGroups: n.engine.ManagedDirGroups(), ManagedDirs: true,
		// The runtime is asked once and the answer kept. The agent starts
		// asking while it dials (agent.go); a hello that comes first waits
		// for that one probe, bounded by its command timeout.
		ResourceLimitsKnown: true, ResourceLimitsUnavailable: n.engine.ResourceLimitsUnavailable(context.Background()),
	}
}
