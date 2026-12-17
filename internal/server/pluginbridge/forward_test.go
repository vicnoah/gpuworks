package pluginbridge

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/extpkg"
	"gpuworks.ai/gpuworks/internal/server/extpkg/layout"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// The principal names who calls as the server authenticated it: a token
// or a member never carries the break-glass flag, a public caller no user,
// and a request id is clipped or replaced so it always fits.
func TestPrincipalForCallers(t *testing.T) {
	r := &Route{Plugin: "acme_backup", Decl: extapi.RouteDecl{Method: "GET", Pattern: "/jobs/{id}", Action: "acme_backup.jobs_get", Access: extapi.RouteMember, Feature: "acme.backup"}}
	cases := []struct {
		name   string
		c      Caller
		check  func(*extapi.Principal) bool
		access string
	}{
		{"admin token", Caller{Kind: extapi.PrincipalToken, UserID: 1, Username: "ada", Role: "admin", PlatformAdmin: true, LocalAdmin: true, APIKeyID: 9, RequestID: "a", Access: extapi.AccessFull},
			func(p *extapi.Principal) bool { return p.PlatformAdmin && !p.LocalAdmin && p.APIKeyID == 9 }, "acme.backup=full"},
		{"member session", Caller{Kind: extapi.PrincipalSession, UserID: 2, Username: "bo", Role: "member", LocalAdmin: true, APIKeyID: 9, RequestID: "a", Access: extapi.AccessReadOnly},
			func(p *extapi.Principal) bool {
				return !p.PlatformAdmin && !p.LocalAdmin && p.APIKeyID == 0 && p.Roles[0] == "member"
			}, "acme.backup=read_only"},
		// The role does not make a platform administrator: the caller's
		// PlatformAdmin (the role ceiling's answer) does, and another
		// tenant's administrator is not one, nor its local administrator.
		{"another tenant's administrator", Caller{Kind: extapi.PrincipalSession, UserID: 4, Username: "acme", Role: "admin", LocalAdmin: true, RequestID: "a", Access: extapi.AccessFull},
			func(p *extapi.Principal) bool {
				return !p.PlatformAdmin && !p.LocalAdmin && p.Roles[0] == "admin"
			}, "acme.backup=full"},
		{"public", Caller{Kind: extapi.PrincipalPublic, UserID: 3, Username: "x", Role: "admin", PlatformAdmin: true, RequestID: "a", Access: extapi.AccessFull},
			func(p *extapi.Principal) bool {
				return p.UserID == 0 && p.Username == "" && len(p.Roles) == 0 && !p.PlatformAdmin
			}, "acme.backup=full"},
	}
	for _, c := range cases {
		p, access := principalFor(r, c.c)
		p.Exp = extapi.PrincipalExpiry(time.Now(), 0)
		if err := p.Validate(); err != nil || !c.check(p) || access != c.access || p.RouteAction != "acme_backup.jobs_get" || p.Route != "/jobs/{id}" {
			t.Errorf("%s: principal %+v (%v), access %q", c.name, p, err, access)
		}
	}
	ungated := &Route{Decl: extapi.RouteDecl{Pattern: "/", Action: "acme_backup.home", Ungated: true}}
	if _, access := principalFor(ungated, Caller{Kind: extapi.PrincipalPublic, Access: extapi.AccessFull}); access != "" {
		t.Fatalf("an ungated route's access = %q", access)
	}
	for in, want := range map[string]string{"req-1": "req-1", strings.Repeat("x", 300): strings.Repeat("x", 128)} {
		if got := requestID(in); got != want {
			t.Errorf("requestID(%.10q) = %.10q", in, got)
		}
	}
	for _, in := range []string{"", "has space", "nul\x00", "é"} {
		if got := requestID(in); len(got) != 32 || got == in {
			t.Errorf("requestID(%q) = %q, want a fresh id", in, got)
		}
	}
}

// The principal names the caller's tenant only to a package that reads it,
// one whose manifest is at schema 2 (Route.CallerTenant): a schema 1
// package receives, byte for byte, the principal it always did, and a
// public caller never carries a tenant. The canonical bytes are what the
// MAC covers.
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestThePrincipalNamesTheTenantOnlyToASchemaTwoPackage ./internal/server/pluginbridge/
func TestThePrincipalNamesTheTenantOnlyToASchemaTwoPackage(t *testing.T) {
	decl := extapi.RouteDecl{Method: "GET", Pattern: "/jobs", Action: "acme_backup.jobs_list", Access: extapi.RouteMember, Ungated: true}
	dave := Caller{Kind: extapi.PrincipalSession, UserID: 31, Username: "dave", Role: "user", TenantID: 2, RequestID: "gw-01/9f2c4e7a-000045"}
	exp := extapi.PrincipalExpiry(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 60)
	canonical := func(r *Route, c Caller) string {
		t.Helper()
		p, _ := principalFor(r, c)
		p.Exp = exp
		if err := p.Validate(); err != nil {
			t.Fatalf("principal %+v: %v", p, err)
		}
		raw, err := extapi.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	schemaOne := canonical(&Route{Plugin: "acme_backup", Decl: decl}, dave)
	if want := `{"exp":"2026-12-01T00:01:05Z","kind":"session","request_id":"gw-01/9f2c4e7a-000045","roles":["user"],"route":"/jobs","route_action":"acme_backup.jobs_list","user_id":31,"username":"dave"}`; schemaOne != want {
		t.Fatalf("schema 1 principal = %s, want %s", schemaOne, want)
	}
	schemaTwo := canonical(&Route{Plugin: "acme_backup", Decl: decl, CallerTenant: true}, dave)
	if want := `{"exp":"2026-12-01T00:01:05Z","kind":"session","request_id":"gw-01/9f2c4e7a-000045","roles":["user"],"route":"/jobs","route_action":"acme_backup.jobs_list","tenant_id":2,"user_id":31,"username":"dave"}`; schemaTwo != want {
		t.Fatalf("schema 2 principal = %s, want %s", schemaTwo, want)
	}
	public := canonical(&Route{Plugin: "acme_backup", Decl: decl, CallerTenant: true}, Caller{Kind: extapi.PrincipalPublic, TenantID: 2, RequestID: "a"})
	if strings.Contains(public, "tenant_id") {
		t.Fatalf("public principal = %s, want no tenant", public)
	}
	// A caller without a tenant is never forwarded to a package that reads
	// one: the call is refused before the plugin host is asked (a zero
	// Bridge has no host, so reaching it would panic), rather than sent
	// without a tenant.
	nobody := dave
	nobody.TenantID = 0
	req, _ := http.NewRequest(http.MethodGet, "/r/jobs", nil)
	resp, err := (&Bridge{}).Forward(context.Background(), &Route{Plugin: "acme_backup", Decl: decl, CallerTenant: true}, req, nobody)
	var pe *messages.ProductError
	if resp != nil || !errors.As(err, &pe) || pe.Code() != messages.ErrorInternal {
		t.Fatalf("forwarding without a tenant = %v, %v; want INTERNAL_ERROR", resp, err)
	}
	h := http.Header{}
	if err := signerFor(&Route{Plugin: "acme_backup", Decl: decl}, nobody)("", make([]byte, 32), h); err != nil || h.Get(extapi.HeaderPrincipal) == "" {
		t.Fatalf("schema 1 signing without a tenant = %v, headers %v; want it signed", err, h)
	}
}

// A route's principal names the caller's tenant exactly when its package's
// verified manifest is of schema 2 or later; a broken package's kept routes
// are never forwarded and name none.
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestTheRouteTableKnowsWhichPackagesReadTheTenant ./internal/server/pluginbridge/
func TestTheRouteTableKnowsWhichPackagesReadTheTenant(t *testing.T) {
	one := entryWith("acme_one", "1.0.0", true, route("GET", "/r"))
	one.Verified.Manifest.Schema = extapi.ManifestSchema
	two := entryWith("acme_two", "1.0.0", true, route("GET", "/r"))
	two.Verified.Manifest.Schema = extapi.ManifestSchema2
	broken := extpkg.Entry{ID: "acme_broken", Version: "1.0.0", Control: layout.Control{Enabled: true}, Err: errors.New("a file changed")}
	tbl := compileRoutes(map[string]extpkg.Entry{"acme_one": one, "acme_two": two, "acme_broken": broken},
		map[string]knownRoutes{"acme_broken": {version: "1.0.0", decls: []extapi.RouteDecl{route("GET", "/r")}}})
	for id, want := range map[string]bool{"acme_one": false, "acme_two": true, "acme_broken": false} {
		r, _, res := tbl.Match("GET", "/"+id+"/r")
		if res != MatchFound || r.CallerTenant != want {
			t.Errorf("%s: %d %+v, want caller tenant %t", id, res, r, want)
		}
	}
}
