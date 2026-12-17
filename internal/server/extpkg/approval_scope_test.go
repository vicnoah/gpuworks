package extpkg

import (
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/pkg/extapi"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestAnUpgradeShowsARouteWidenedToEveryTenant ./internal/server/extpkg/

// A route that a schema 2 upgrade gives tenant scope is reached by every
// tenant's accounts, so the approval diff lists it as removed at platform
// scope and added at tenant scope; a route whose scope stays is unchanged.
func TestAnUpgradeShowsARouteWidenedToEveryTenant(t *testing.T) {
	route := func(pattern, scope string) extapi.RouteDecl {
		return extapi.RouteDecl{Method: "GET", Pattern: pattern, Action: "acme_backup.list", Access: extapi.RouteMember, Scope: scope, Ungated: true}
	}
	old := &Verified{Manifest: &extapi.Manifest{Schema: extapi.ManifestSchema, Version: "1.0.0",
		Routes: []extapi.RouteDecl{route("/jobs", ""), route("/status", "")}}}
	next := &Verified{Manifest: &extapi.Manifest{Schema: extapi.ManifestSchema2, Version: "2.0.0",
		Routes: []extapi.RouteDecl{route("/jobs", extapi.RouteScopeTenant), route("/status", extapi.RouteScopePlatform)}}}
	d := DiffApproval(old, next)
	if !slices.Equal(d.RoutesAdded, []string{"GET /jobs member tenant"}) || !slices.Equal(d.RoutesRemoved, []string{"GET /jobs member"}) {
		t.Fatalf("routes added %q, removed %q", d.RoutesAdded, d.RoutesRemoved)
	}
}
