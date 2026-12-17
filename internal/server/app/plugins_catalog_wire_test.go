package app

import (
	"encoding/json"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/pluginbridge"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// On the wire, a catalog entry a cluster member reports carries
// installable false and PLUGIN_CLUSTER_UNSUPPORTED as its reason, with the
// action and id; the reason replaces the refusal of a newer build, which
// stays in refused. An entry of a single server is unchanged.
func TestPluginCatalogEntryOnTheWireCarriesTheClusterReason(t *testing.T) {
	refused := []pluginbridge.CatalogRefusal{{Version: "2.0.0", Code: "PLUGIN_NEEDS_NEWER_CORE", Params: map[string]any{"capability": "host.notify"}, Message: "needs a newer core"}}
	for _, tc := range []struct {
		name string
		e    pluginbridge.CatalogEntry
		want string
	}{
		{"cluster member", pluginbridge.CatalogEntry{ID: "acme_backup", Publisher: "acme", Installed: "1.0.0", Best: &extapi.IndexEntry{Version: "1.1.0"},
			Refused: refused, Unavailable: &pluginbridge.CatalogRefusal{Code: "PLUGIN_CLUSTER_UNSUPPORTED", Params: map[string]any{"action": "upgrade", "id": "acme_backup"}, Message: "refused on a cluster"}},
			`{"id":"acme_backup","publisher":"acme","installed":"1.0.0","best_version":"1.1.0","installable":false,` +
				`"reason":{"code":"PLUGIN_CLUSTER_UNSUPPORTED","params":{"action":"upgrade","id":"acme_backup"},"message":"refused on a cluster"},` +
				`"refused":[{"version":"2.0.0","message":{"code":"PLUGIN_NEEDS_NEWER_CORE","params":{"capability":"host.notify"},"message":"needs a newer core"}}]}`},
		{"single server", pluginbridge.CatalogEntry{ID: "acme_backup", Publisher: "acme", Installed: "1.0.0", Best: &extapi.IndexEntry{Version: "1.1.0"}, Installable: true, Refused: refused},
			`{"id":"acme_backup","publisher":"acme","installed":"1.0.0","best_version":"1.1.0","installable":true,` +
				`"refused":[{"version":"2.0.0","message":{"code":"PLUGIN_NEEDS_NEWER_CORE","params":{"capability":"host.notify"},"message":"needs a newer core"}}]}`},
	} {
		got, err := json.Marshal(pluginCatalogEntryDTO(tc.e))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}
