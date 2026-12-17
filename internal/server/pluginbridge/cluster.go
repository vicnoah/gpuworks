package pluginbridge

import (
	"fmt"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// Until plugin packages and their install record are replicated, a
// control-plane cluster carries no plugins: an install or upgrade on a
// member would leave the package on that member only, and a new leader
// would run without it (docs/adr/0120-member-local-data-in-a-cluster.md,
// decision 5). Both the API (Config.ClusterMember) and the offline
// commands refuse them before reading the package.

// The actions RefuseOnCluster names.
const (
	ClusterActionInstall = "install"
	ClusterActionUpgrade = "upgrade"
)

// RefuseOnCluster is the refusal of action (ClusterActionInstall or
// ClusterActionUpgrade) on a cluster member: PLUGIN_CLUSTER_UNSUPPORTED with
// the action and the package id an upgrade through the API names, empty
// otherwise.
func RefuseOnCluster(action, id string) error {
	return refuseOnCluster(action, id)
}

func refuseOnCluster(action, id string) *messages.ProductError {
	text := fmt.Sprintf("plugin %s is refused on a control-plane cluster: plugins cannot be installed or upgraded on a cluster yet, as the package would be on this member only; nothing changed", action)
	return messages.NewProductError(messages.ErrorPluginClusterUnsupported, text, map[string]any{"action": action, "id": id})
}

// clusterRefusal is what the catalog reports for e on a cluster member: the
// refusal an install (or, for an installed package, an upgrade) would get.
func clusterRefusal(e CatalogEntry) *CatalogRefusal {
	pe := refuseOnCluster(ClusterActionInstall, "")
	if e.Installed != "" {
		pe = refuseOnCluster(ClusterActionUpgrade, e.ID)
	}
	return &CatalogRefusal{Code: pe.Code(), Params: pe.Params(), Message: pe.Error()}
}
