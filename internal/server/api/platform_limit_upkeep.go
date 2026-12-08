package api

// Upkeep writes (ADR 0091, amendment of 2026-12-04) are served while the
// whole server is read-only and refused while it is locked. They make the
// server run nothing more and give new work no node, card or replica it did
// not have: they configure what is already there, or put a replica that is
// already counted back on the cards it never gave up. While read-only the
// data plane keeps answering, so an operator keeps it usable: a sleeping
// deployment can be woken, a client given a new API key, a setting saved.
// While locked the data plane is refused, so none of them is of use and
// each stays refused like any change.
//
// The list is closed, like the reducing writes: a route is here because it
// was decided, never because of its method or its name. None names a
// judge, since none's effect depends on its body. A check that makes a node
// open a listener or mount something (the deployment preflight, the storage
// probe) is not here, and neither is any write that creates, starts or
// grows a deployment or brings a node in.
var platformUpkeepWrites = map[string]bool{
	// Waking puts a sleeping replica back on the cards its placement still
	// names: a sleeping instance stays active (store.NodeWork counts it),
	// keeps its replica and its cards, and the wake is admitted only where
	// they still fit (planning.OrderWake). It takes back memory on those
	// cards, never another card or node.
	"POST /api/v1/deployments/{id}/wake": true,
	"POST /api/v1/instances/{uuid}/wake": true,
	// Lets a request end a held sleep, waking nothing now; and withdraws
	// the wakes that wait for room.
	"POST /api/v1/deployments/{id}/wake-on-request": true,
	"DELETE /api/v1/deployments/{id}/wake-waiting":  true,
	// Settings: the generic route and the ones it sends its keys to.
	"PUT /api/v1/settings/{key}":            true,
	"PATCH /api/v1/security/settings":       true,
	"PATCH /api/v1/branding":                true,
	"PUT /api/v1/data-retention":            true,
	"PUT /api/v1/telemetry/export":          true,
	"POST /api/v1/telemetry/export/test":    true,
	"PUT /api/v1/mcp/settings":              true,
	"PATCH /api/v1/storages/settings":       true,
	"POST /api/v1/pull/source-rules":        true,
	"PUT /api/v1/pull/source-rules/order":   true,
	"PUT /api/v1/pull/source-rules/{id}":    true,
	"DELETE /api/v1/pull/source-rules/{id}": true,
	"POST /api/v1/pull/source-rules/test":   true,
	"POST /api/v1/pull/proxies":             true,
	"PUT /api/v1/pull/proxies/order":        true,
	"PUT /api/v1/pull/proxies/{id}":         true,
	"DELETE /api/v1/pull/proxies/{id}":      true,
	// API keys are the data plane's credentials, and the data plane is
	// served while read-only.
	"POST /api/v1/apikeys":                  true,
	"DELETE /api/v1/apikeys/{prefix}":       true,
	"PUT /api/v1/apikeys/{prefix}/scope":    true,
	"PUT /api/v1/apikeys/{prefix}/priority": true,
}
