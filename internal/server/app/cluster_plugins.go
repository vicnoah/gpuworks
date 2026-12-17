package app

import (
	"fmt"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/extpkg/layout"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// refuseInstalledPlugins is CLUSTER_PLUGINS_INSTALLED when dataDir has
// plugins installed, nil when it has none. Until plugin packages and their
// install record are replicated, a control-plane cluster carries no
// plugins: making a cluster of the server, or joining one with this data
// directory, would leave its plugins on one member only
// (docs/adr/0120-member-local-data-in-a-cluster.md, decision 5).
func refuseInstalledPlugins(dataDir string) error {
	ids, err := layout.New(dataDir).Installed()
	if err != nil {
		return fmt.Errorf("read the plugins installed in %s: %w", dataDir, err)
	}
	if len(ids) == 0 {
		return nil
	}
	plugins := strings.Join(ids, ",")
	return messages.NewProductError(messages.ErrorClusterPluginsInstalled,
		fmt.Sprintf("plugins %s are installed, which a control-plane cluster cannot carry yet; uninstall them (gpuworks plugin uninstall) and run the command again; nothing changed", plugins),
		map[string]any{"plugins": plugins})
}
