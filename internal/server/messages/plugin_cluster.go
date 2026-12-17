package messages

// Plugins on a control-plane cluster. Until plugin packages and their
// install record are replicated, a cluster carries no plugins: installs and
// upgrades on a member are refused, and so is making a cluster of a server,
// or joining one with a data directory, that has plugins installed
// (docs/adr/0120-member-local-data-in-a-cluster.md, decision 5).
const (
	// ErrorPluginClusterUnsupported: this server is a member of a
	// control-plane cluster, where plugins cannot be installed or upgraded
	// yet; a package would be on this member only. {action} is install or
	// upgrade, and {id} the package an upgrade through the API names
	// (empty otherwise: the package is not read). Nothing changed.
	ErrorPluginClusterUnsupported = "PLUGIN_CLUSTER_UNSUPPORTED"
	// ErrorClusterPluginsInstalled: the data directory has plugins
	// installed ({plugins}, comma-separated ids), which a control-plane
	// cluster cannot carry yet, so it is not made a cluster or joined to
	// one. Uninstalling them (gpuworks plugin uninstall) lets the command
	// run; nothing changed.
	ErrorClusterPluginsInstalled = "CLUSTER_PLUGINS_INSTALLED"
)

// PluginClusterCodes lists the codes above, for the check that the console
// carries text for each.
func PluginClusterCodes() []string {
	return []string{ErrorPluginClusterUnsupported, ErrorClusterPluginsInstalled}
}
