package api

import (
	"bytes"
	"net/http"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestExtensionRoutesOfTenantScope|TestAHiddenFeature|TestARoleRoute' ./internal/server/api/

// scopeRig mounts the compiled extension acme and the plugin acme_fake,
// each with a member and an administrator route of tenant scope, a platform
// route and a tenant route behind the hidden feature acme.hidden, with
// sessions of tenant 2's administrator carol and member dave.
type scopeRig struct {
	*dynamicRig
	ext         *countingExtension
	carol, dave string
}

func newScopeRig(t *testing.T) *scopeRig {
	t.Helper()
	ext := &countingExtension{name: "acme", routes: []RouteSpec{
		{Method: http.MethodGet, Pattern: "/x/acme/mine", Action: "acme.read", Community: true, Scope: RouteScopeTenant},
		{Method: http.MethodPost, Pattern: "/x/acme/mine", Access: AccessAdmin, Action: "acme.manage", Community: true, Scope: RouteScopeTenant},
		{Method: http.MethodPost, Pattern: "/x/acme/console", Access: AccessAdminSession, Action: "acme.console", Community: true, Scope: RouteScopeTenant},
		{Method: http.MethodGet, Pattern: "/x/acme/fleet", Action: "acme.fleet", Community: true},
		{Method: http.MethodGet, Pattern: "/x/acme/secret", Action: "acme.secret", Feature: "acme.hidden"},
		{Method: http.MethodGet, Pattern: "/x/acme/secret-mine", Action: "acme.secret_mine", Feature: "acme.hidden", Scope: RouteScopeTenant},
	}}
	tenant := func(r *DynamicRoute) { r.Scope = RouteScopeTenant }
	rig := newDynamicRig(t, []DynamicRoute{
		dynRoute(http.MethodGet, "/mine", DynamicMember, tenant, func(r *DynamicRoute) { r.Action = "acme_fake.read" }),
		dynRoute(http.MethodPost, "/mine", DynamicAdmin, tenant, func(r *DynamicRoute) { r.Action = "acme_fake.manage" }),
		dynRoute(http.MethodPost, "/console", DynamicAdminSession, tenant, func(r *DynamicRoute) { r.Action = "acme_fake.console" }),
		dynRoute(http.MethodGet, "/fleet", DynamicMember, func(r *DynamicRoute) { r.Action = "acme_fake.fleet" }),
		dynRoute(http.MethodGet, "/secret", DynamicMember, func(r *DynamicRoute) { r.Action = "acme_fake.secret"; r.Feature = "acme.hidden" }),
		dynRoute(http.MethodGet, "/secret-mine", DynamicAdmin, tenant, func(r *DynamicRoute) { r.Action = "acme_fake.secret_mine"; r.Feature = "acme.hidden" }),
	}, func(d *Deps) { d.Extensions.Extensions = []Extension{ext} })
	rig.src.set(map[featuregate.Key]featuregate.Availability{"acme.backup": {Access: featuregate.Full}, "acme.hidden": {Access: featuregate.Hidden}})
	return &scopeRig{dynamicRig: rig, ext: ext,
		carol: secondTenantSession(t, rig.st, rig.signer, "carol", auth.RoleAdmin),
		dave:  secondTenantSession(t, rig.st, rig.signer, "dave", "user")}
}

// A route of tenant scope answers an account of any tenant within its level
// (ADR 0101 decision 7): tenant 2's administrator reaches the member and
// administrator routes of a compiled module and a plugin, its member the
// member routes, and the member is refused an administrator's route only
// for the level, ADMINISTRATOR_REQUIRED, as a member of the default tenant
// is. A route that declares no scope is still platform scope, 403
// ACTION_NOT_ALLOWED to both. The default tenant's answers are unchanged.
func TestExtensionRoutesOfTenantScopeAnswerEveryTenant(t *testing.T) {
	rig := newScopeRig(t)
	for _, tc := range []struct {
		who, bearer, method, path string
		want                      int
		code                      string
	}{
		{"tenant 2 admin", rig.carol, http.MethodGet, "/api/v1/x/acme/mine", http.StatusNoContent, ""},
		{"tenant 2 admin", rig.carol, http.MethodPost, "/api/v1/x/acme/mine", http.StatusNoContent, ""},
		{"tenant 2 admin", rig.carol, http.MethodPost, "/api/v1/x/acme/console", http.StatusNoContent, ""},
		{"tenant 2 admin", rig.carol, http.MethodGet, "/api/v1/x/acme_fake/mine", http.StatusOK, ""},
		{"tenant 2 admin", rig.carol, http.MethodPost, "/api/v1/x/acme_fake/mine", http.StatusOK, ""},
		{"tenant 2 admin", rig.carol, http.MethodPost, "/api/v1/x/acme_fake/console", http.StatusOK, ""},
		{"tenant 2 member", rig.dave, http.MethodGet, "/api/v1/x/acme/mine", http.StatusNoContent, ""},
		{"tenant 2 member", rig.dave, http.MethodGet, "/api/v1/x/acme_fake/mine", http.StatusOK, ""},
		{"tenant 2 member", rig.dave, http.MethodPost, "/api/v1/x/acme/mine", http.StatusForbidden, ErrorAdministratorRequired},
		{"tenant 2 member", rig.dave, http.MethodPost, "/api/v1/x/acme_fake/mine", http.StatusForbidden, ErrorAdministratorRequired},
		{"tenant 2 admin", rig.carol, http.MethodGet, "/api/v1/x/acme/fleet", http.StatusForbidden, ErrorActionNotAllowed},
		{"tenant 2 member", rig.dave, http.MethodGet, "/api/v1/x/acme_fake/fleet", http.StatusForbidden, ErrorActionNotAllowed},
		{"default member", rig.member, http.MethodGet, "/api/v1/x/acme/mine", http.StatusNoContent, ""},
		{"default member", rig.member, http.MethodGet, "/api/v1/x/acme_fake/fleet", http.StatusOK, ""},
		{"default member", rig.member, http.MethodPost, "/api/v1/x/acme/mine", http.StatusForbidden, ErrorAdministratorRequired},
		{"default member", rig.member, http.MethodPost, "/api/v1/x/acme_fake/mine", http.StatusForbidden, ErrorAdministratorRequired},
		{"default admin", rig.session, http.MethodPost, "/api/v1/x/acme/mine", http.StatusNoContent, ""},
		{"default admin", rig.session, http.MethodGet, "/api/v1/x/acme/fleet", http.StatusNoContent, ""},
		{"default admin", rig.session, http.MethodPost, "/api/v1/x/acme_fake/mine", http.StatusOK, ""},
	} {
		handled, called := rig.ext.calls.Load(), rig.dyn.calls.Load()
		rec := rig.do(tc.bearer, tc.method, tc.path, "{}")
		if rec.Code != tc.want {
			t.Fatalf("%s %s %s = %d %s, want %d", tc.who, tc.method, tc.path, rec.Code, rec.Body, tc.want)
		}
		if tc.code == "" {
			continue
		}
		if code, _ := refusalOf(t, rec); code != tc.code {
			t.Fatalf("%s %s %s = %s, want %s", tc.who, tc.method, tc.path, rec.Body, tc.code)
		}
		if rig.ext.calls.Load() != handled || rig.dyn.calls.Load() != called {
			t.Fatalf("%s %s %s was refused but reached the handler or the plugin", tc.who, tc.method, tc.path)
		}
	}
	// The plugin host is handed the caller's tenant, which a schema 2
	// package's principal names; the default tenant's callers carry 1.
	for _, c := range []struct {
		bearer string
		tenant uint
	}{{rig.dave, 2}, {rig.member, 1}} {
		if rec := rig.do(c.bearer, http.MethodGet, "/api/v1/x/acme_fake/mine", ""); rec.Code != http.StatusOK {
			t.Fatalf("GET /x/acme_fake/mine = %d %s", rec.Code, rec.Body)
		}
		if got := rig.dyn.last.Load().caller.TenantID; got != c.tenant {
			t.Fatalf("plugin caller's tenant = %d, want %d", got, c.tenant)
		}
	}
	code, params := refusalOf(t, rig.do(rig.carol, http.MethodGet, "/api/v1/x/acme_fake/fleet", ""))
	if code != ErrorActionNotAllowed || params["action"] != "acme_fake.fleet" || params["extension"] != "acme_fake" {
		t.Fatalf("platform plugin route to tenant 2 = %s %v, want ACTION_NOT_ALLOWED naming acme_fake.fleet", code, params)
	}
}

// A hidden feature answers 404 before any 403 an action earns (ADR 0101
// decision 7, ADR 0081 decision 6): tenant 2's callers, who lack the scope
// of a platform route, get the feature's 404 on its routes, compiled and
// plugin, and not ACTION_NOT_ALLOWED, which would tell them the feature
// exists. Only a refusal for the level alone stays ahead of the gate, where
// the administrator check always stood: a member of either tenant gets
// ADMINISTRATOR_REQUIRED on a hidden administrator's route of tenant scope.
func TestAHiddenFeatureAnswersNotFoundBeforeTheScope(t *testing.T) {
	rig := newScopeRig(t)
	for _, tc := range []struct {
		who, bearer, path string
		want              int
		code              string
	}{
		{"tenant 2 admin", rig.carol, "/api/v1/x/acme/secret", http.StatusNotFound, ""},
		{"tenant 2 member", rig.dave, "/api/v1/x/acme/secret", http.StatusNotFound, ""},
		{"tenant 2 admin", rig.carol, "/api/v1/x/acme_fake/secret", http.StatusNotFound, ""},
		{"tenant 2 member", rig.dave, "/api/v1/x/acme_fake/secret", http.StatusNotFound, ""},
		{"tenant 2 admin", rig.carol, "/api/v1/x/acme/secret-mine", http.StatusNotFound, ""},
		{"tenant 2 admin", rig.carol, "/api/v1/x/acme_fake/secret-mine", http.StatusNotFound, ""},
		{"default member", rig.member, "/api/v1/x/acme/secret", http.StatusNotFound, ""},
		{"tenant 2 member", rig.dave, "/api/v1/x/acme_fake/secret-mine", http.StatusForbidden, ErrorAdministratorRequired},
		{"default member", rig.member, "/api/v1/x/acme_fake/secret-mine", http.StatusForbidden, ErrorAdministratorRequired},
	} {
		rec := rig.do(tc.bearer, http.MethodGet, tc.path, "")
		if rec.Code != tc.want {
			t.Fatalf("%s GET %s = %d %s, want %d", tc.who, tc.path, rec.Code, rec.Body, tc.want)
		}
		if tc.code != "" {
			if code, _ := refusalOf(t, rec); code != tc.code {
				t.Fatalf("%s GET %s = %s, want %s", tc.who, tc.path, rec.Body, tc.code)
			}
		}
	}
	if rig.ext.calls.Load() != 0 || rig.dyn.calls.Load() != 0 {
		t.Fatal("a route behind the hidden feature reached its handler or plugin")
	}
}

// Until a package grants roles, a role route is taken only by platform
// administrators (ADR 0101 decision 7, revising ADR 0081 step 1): their
// answers are byte for byte an administrator's route's, and everyone else
// who passes authentication and the feature gate gets 403
// ACTION_NOT_ALLOWED naming the action, members and tenant 2's
// administrator included, whatever the route's scope. A hidden feature
// still answers 404 first, and a read token still only reads.
func TestARoleRouteTakesOnlyPlatformAdministrators(t *testing.T) {
	var routes []DynamicRoute
	for _, scope := range []RouteScope{RouteScopePlatform, RouteScopeTenant} {
		for _, feature := range []featuregate.Key{"acme.backup", "acme.hidden"} {
			for _, access := range []DynamicAccess{DynamicAdmin, DynamicRole} {
				for _, method := range []string{http.MethodGet, http.MethodPost} {
					routes = append(routes, dynRoute(method, "/"+access.String()+"/"+scope.String()+"/"+string(feature), access, func(r *DynamicRoute) {
						r.Scope, r.Feature, r.Action = scope, feature, "acme_fake.guarded"
					}))
				}
			}
		}
	}
	rig := newDynamicRig(t, routes)
	rig.src.set(map[featuregate.Key]featuregate.Availability{"acme.backup": {Access: featuregate.Full}, "acme.hidden": {Access: featuregate.Hidden}})
	rig.dyn.serve(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, map[string]any{"ok": true}) })
	callers := []struct {
		who, bearer   string
		platformAdmin bool
	}{
		{"anonymous", "", false},
		{"default member", rig.member, false},
		{"read token", rig.read, true},
		{"write token", rig.write, true},
		{"default admin", rig.session, true},
		{"tenant 2 admin", secondTenantSession(t, rig.st, rig.signer, "carol", auth.RoleAdmin), false},
		{"tenant 2 member", secondTenantSession(t, rig.st, rig.signer, "dave", "user"), false},
	}
	for _, c := range callers {
		for _, scope := range []RouteScope{RouteScopePlatform, RouteScopeTenant} {
			for _, feature := range []string{"acme.backup", "acme.hidden"} {
				for _, method := range []string{http.MethodGet, http.MethodPost} {
					tail := "/" + scope.String() + "/" + feature
					calls := rig.dyn.calls.Load()
					rec := rig.do(c.bearer, method, "/api/v1/x/acme_fake/role"+tail, "{}")
					called := rig.dyn.calls.Load() > calls
					status, code := http.StatusForbidden, ErrorActionNotAllowed
					switch {
					case c.bearer == "":
						status, code = http.StatusUnauthorized, ErrorAuthenticationRequired
					case c.who == "read token" && method == http.MethodPost:
						code = ErrorPlatformTokenReadOnly
					case feature == "acme.hidden":
						status, code = http.StatusNotFound, ""
					case c.platformAdmin:
						status, code = http.StatusOK, ""
					}
					if rec.Code != status || called != (status == http.StatusOK) {
						t.Fatalf("%s %s role%s = %d %s (plugin %t), want %d %s", c.who, method, tail, rec.Code, rec.Body, called, status, code)
					}
					if code != "" {
						got, params := refusalOf(t, rec)
						if got != code || (code == ErrorActionNotAllowed && (params["action"] != "acme_fake.guarded" || params["extension"] != "acme_fake")) {
							t.Fatalf("%s %s role%s = %s %v, want %s", c.who, method, tail, got, params, code)
						}
					}
					if !c.platformAdmin {
						continue
					}
					// A platform administrator's answer is the administrator
					// route's, and the plugin hears the same caller.
					var roleCaller DynamicCaller
					if called {
						roleCaller = rig.dyn.last.Load().caller
					}
					admin := rig.do(c.bearer, method, "/api/v1/x/acme_fake/admin"+tail, "{}")
					if admin.Code != rec.Code || !bytes.Equal(admin.Body.Bytes(), rec.Body.Bytes()) {
						t.Fatalf("%s %s role%s = %d %s, the admin route %d %s", c.who, method, tail, rec.Code, rec.Body, admin.Code, admin.Body)
					}
					if called {
						adminCaller := rig.dyn.last.Load().caller
						roleCaller.RequestID, adminCaller.RequestID = "", ""
						if roleCaller != adminCaller {
							t.Fatalf("%s %s role%s: plugin heard %+v, the admin route %+v", c.who, method, tail, roleCaller, adminCaller)
						}
					}
				}
			}
		}
	}
	route := dynRoute(http.MethodPost, "/jobs", DynamicRole, func(r *DynamicRoute) { r.Scope = RouteScopeTenant })
	if line, want := route.inventoryLine(), "POST /api/v1/x/acme_fake/jobs [access=role] [scope=tenant] [action=acme_fake.x] [ungated] [x=acme_fake@1.0.0]"; line != want {
		t.Fatalf("inventory line %q, want %q", line, want)
	}
}
