package api

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestExtensionRoutes ./internal/server/api/

// secondTenantSession is a session bearer for a new account of tenant 2
// with role, made as the server makes one: the session records tenant 2,
// and every request reads the account there.
func secondTenantSession(t *testing.T, st *store.Store, signer *auth.TokenSigner, username, role string) string {
	t.Helper()
	var tenants int64
	if err := st.DB().Model(&store.Tenant{}).Where("id = ?", 2).Count(&tenants).Error; err != nil {
		t.Fatal(err)
	}
	if tenants == 0 {
		if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	hash, err := auth.HashPassword("gpuworks-test-password-2026")
	if err != nil {
		t.Fatal(err)
	}
	user := store.User{TenantID: 2, Username: username, Role: role, PasswordHash: hash}
	if err := st.DB().Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	_, session, err := st.CreateManagementSession(&user, time.Hour, 24*time.Hour)
	if err != nil || session.TenantID != 2 {
		t.Fatalf("session for %s = %+v, %v", username, session, err)
	}
	bearer, err := signer.Sign(auth.Claims{UserID: user.ID, Username: username, Role: role, SessionID: session.TokenHash})
	if err != nil {
		t.Fatal(err)
	}
	return bearer
}

// countingExtension mounts routes that answer 204 and counts the calls that
// reach them.
type countingExtension struct {
	name   string
	routes []RouteSpec
	calls  atomic.Int64
}

func (c *countingExtension) Name() string { return c.name }
func (c *countingExtension) Routes(m Mounter) {
	for _, spec := range c.routes {
		m.Handle(spec, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			c.calls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
	}
}

// An extension route declares no scope yet, so it is an action of platform
// scope (ADR 0101 decision 7): a compiled route of any access and a plugin
// route of any access but public answer an account outside the default
// tenant, administrator or member, by session or platform token, 403
// ACTION_NOT_ALLOWED naming the route's
// action and extension, and never reach the handler or the plugin; the
// default tenant's member still reaches the member routes, and the
// administrator every route.
func TestExtensionRoutesRefuseCallersOutsideTheDefaultTenant(t *testing.T) {
	ext := &countingExtension{name: "acme", routes: []RouteSpec{
		{Method: http.MethodGet, Pattern: "/x/acme/items", Action: "acme.read", Community: true},
		{Method: http.MethodPost, Pattern: "/x/acme/items", Action: "acme.write", Community: true},
		{Method: http.MethodPost, Pattern: "/x/acme/admin", Access: AccessAdmin, Action: "acme.admin", Community: true},
		{Method: http.MethodPost, Pattern: "/x/acme/console", Access: AccessAdminSession, Action: "acme.console", Community: true},
	}}
	rig := newDynamicRig(t, []DynamicRoute{
		dynRoute(http.MethodGet, "/items", DynamicMember, func(r *DynamicRoute) { r.Action = "acme_fake.read" }),
		dynRoute(http.MethodPost, "/admin", DynamicAdmin, func(r *DynamicRoute) { r.Action = "acme_fake.admin" }),
		dynRoute(http.MethodPost, "/console", DynamicAdminSession, func(r *DynamicRoute) { r.Action = "acme_fake.console" }),
		dynRoute(http.MethodGet, "/hook", DynamicPublic),
	}, func(d *Deps) { d.Extensions.Extensions = []Extension{ext} })
	carolAdmin := secondTenantSession(t, rig.st, rig.signer, "carol", auth.RoleAdmin)
	daveMember := secondTenantSession(t, rig.st, rig.signer, "dave", "user")
	var carol store.User
	if err := rig.st.DB().Where("tenant_id = ? AND username = ?", 2, "carol").First(&carol).Error; err != nil {
		t.Fatal(err)
	}
	carolToken, _, err := rig.st.InTenant(2).CreatePlatformToken(carol.ID, "carol-ci", store.PlatformTokenWrite, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		method, path, action, extension string
		sessionOnly                     bool
	}{
		{http.MethodGet, "/api/v1/x/acme/items", "acme.read", "acme", false},
		{http.MethodPost, "/api/v1/x/acme/items", "acme.write", "acme", false},
		{http.MethodPost, "/api/v1/x/acme/admin", "acme.admin", "acme", false},
		{http.MethodPost, "/api/v1/x/acme/console", "acme.console", "acme", true},
		{http.MethodGet, "/api/v1/x/acme_fake/items", "acme_fake.read", "acme_fake", false},
		{http.MethodPost, "/api/v1/x/acme_fake/admin", "acme_fake.admin", "acme_fake", false},
		{http.MethodPost, "/api/v1/x/acme_fake/console", "acme_fake.console", "acme_fake", true},
	} {
		callers := map[string]string{"tenant 2 admin": carolAdmin, "tenant 2 member": daveMember}
		if !tc.sessionOnly {
			callers["tenant 2 admin's platform token"] = carolToken
		}
		for who, bearer := range callers {
			handled, called := ext.calls.Load(), rig.dyn.calls.Load()
			rec := rig.do(bearer, tc.method, tc.path, "{}")
			code, params := refusalOf(t, rec)
			if rec.Code != http.StatusForbidden || code != ErrorActionNotAllowed || params["action"] != tc.action || params["extension"] != tc.extension {
				t.Fatalf("%s %s %s = %d %s, want 403 ACTION_NOT_ALLOWED {action:%s, extension:%s}", who, tc.method, tc.path, rec.Code, rec.Body, tc.action, tc.extension)
			}
			if ext.calls.Load() != handled || rig.dyn.calls.Load() != called {
				t.Fatalf("%s %s %s reached the handler or the plugin", who, tc.method, tc.path)
			}
		}
	}
	for _, tc := range []struct {
		bearer, method, path string
		want                 int
	}{
		{rig.member, http.MethodGet, "/api/v1/x/acme/items", http.StatusNoContent},
		{rig.member, http.MethodPost, "/api/v1/x/acme/items", http.StatusNoContent},
		{rig.member, http.MethodGet, "/api/v1/x/acme_fake/items", http.StatusOK},
		{rig.session, http.MethodPost, "/api/v1/x/acme/admin", http.StatusNoContent},
		{rig.session, http.MethodPost, "/api/v1/x/acme_fake/admin", http.StatusOK},
		{rig.session, http.MethodPost, "/api/v1/x/acme/console", http.StatusNoContent},
		{rig.session, http.MethodPost, "/api/v1/x/acme_fake/console", http.StatusOK},
		{"", http.MethodGet, "/api/v1/x/acme_fake/hook", http.StatusOK},
	} {
		if rec := rig.do(tc.bearer, tc.method, tc.path, "{}"); rec.Code != tc.want {
			t.Fatalf("default tenant %s %s = %d %s, want %d", tc.method, tc.path, rec.Code, rec.Body, tc.want)
		}
	}
}

// The console manifest lists an account outside the default tenant no
// extension menu entry, since none of their routes answers it; the default
// tenant's member keeps them.
func TestExtensionRoutesLeaveTheMenuOfCallersOutsideTheDefaultTenant(t *testing.T) {
	ext := fakeNavExtension{fakeExtension{name: "fake", nav: []dto.NavContribution{
		{ID: "fake-about", Group: "system", LabelKey: "fake:nav.about", Route: "/fake/about"},
	}}}
	rig := newTokenRig(t, func(d *Deps) { d.Extensions = ExtensionDeps{Extensions: []Extension{ext}} })
	member := sessionFor(t, rig, "user")
	for who, c := range map[string]struct {
		bearer string
		nav    string
	}{
		"default admin":   {rig.session, `"nav":[{"id":"fake-about","group":"system","label_key":"fake:nav.about","route":"/fake/about"}]`},
		"default member":  {member, `"nav":[{"id":"fake-about","group":"system","label_key":"fake:nav.about","route":"/fake/about"}]`},
		"tenant 2 admin":  {secondTenantSession(t, rig.st, rig.signer, "carol", auth.RoleAdmin), `"nav":[]`},
		"tenant 2 member": {secondTenantSession(t, rig.st, rig.signer, "dave", "user"), `"nav":[]`},
	} {
		rec := rig.do(c.bearer, http.MethodGet, "/api/v1/console/manifest", "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), c.nav) {
			t.Fatalf("%s: manifest = %d %s, want %s", who, rec.Code, rec.Body, c.nav)
		}
	}
}
