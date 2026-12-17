package store

import "slices"

// The business settings a single server keeps in server.yaml and a member of
// a control plane cluster keeps in the replicated database, one settings row
// each, so every member acts on the same values whichever member saved them
// (ADR 0120 decision 6). A single server never writes them. Their values and
// how they are read are package clustersettings'. Each row is platform data
// (ADR 0094 decision 9: Setting is platform-owned).
const (
	// SettingUpdateChannel holds server.yaml's update_channel as a JSON
	// string; "" follows the build's channel.
	SettingUpdateChannel SettingKey = "update_channel"
	// SettingAutoCheckUpdates holds server.yaml's auto_check_updates as a
	// JSON boolean.
	SettingAutoCheckUpdates SettingKey = "auto_check_updates"
	// SettingUsageReport holds server.yaml's usage_report as a JSON boolean.
	SettingUsageReport SettingKey = "usage_report"
	// SettingOutboundPolicy holds server.yaml's outbound_restrict_private_hosts
	// and outbound_allow_private_hosts as one JSON object
	// (clustersettings.OutboundPolicy).
	SettingOutboundPolicy SettingKey = "outbound_policy"
)

// ServerFileSettingKeys are the four keys.
func ServerFileSettingKeys() []SettingKey {
	return []SettingKey{SettingUpdateChannel, SettingAutoCheckUpdates, SettingUsageReport, SettingOutboundPolicy}
}

// IsServerFileSetting reports one of the four keys: each is read and written
// through its own route (update channel, automatic checks, usage report,
// outbound policy), never through the generic settings routes.
func IsServerFileSetting(key SettingKey) bool { return slices.Contains(ServerFileSettingKeys(), key) }
