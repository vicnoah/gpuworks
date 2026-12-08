package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// restrictionRig is a router with a compiled extension "fake", the fake
// plugin host serving acme_fake's routes, and action restrictions that can
// be changed between requests, as pushed state publishes them.
type restrictionRig struct {
	*dynamicRig
	restrictions atomic.Pointer[auth.ActionRestrictions]
	memberID     uint
	adminID      uint
	memberWrite  string
}

func newRestrictionRig(t *testing.T) *restrictionRig {
	t.Helper()
	rr := &restrictionRig{}
	ext := fakeExtension{name: "fake", routes: []RouteSpec{
		{Method: http.MethodGet, Pattern: "/x/fake/items", Access: AccessRead, Action: "fake.read", Community: true},
		{Method: http.MethodPost, Pattern: "/x/fake/items", Access: AccessRead, Action: "fake.write", Community: true},
		{Method: http.MethodGet, Pattern: "/x/fake/hidden", Access: AccessRead, Action: "fake.read", Feature: "acme.hidden"},
		{Method: http.MethodPost, Pattern: "/x/fake/admin", Access: AccessAdmin, Action: "fake.manage", Community: true},
	}}
	rr.dynamicRig = newDynamicRig(t, []DynamicRoute{
		dynRoute("GET", "/items", DynamicMember, func(r *DynamicRoute) { r.Action = "acme_fake.read" }),
		dynRoute("POST", "/items", DynamicMember, func(r *DynamicRoute) { r.Action = "acme_fake.write" }),
		dynRoute("GET", "/hidden", DynamicMember, func(r *DynamicRoute) { r.Action = "acme_fake.read"; r.Feature = "acme.hidden" }),
	}, func(d *Deps) {
		d.Extensions.Extensions = []Extension{ext}
		d.Extensions.Restrictions = rr.restrictions.Load
	})
	var member, admin store.User
	if err := rr.st.DB().Where("username = ?", "member").First(&member).Error; err != nil {
		t.Fatal(err)
	}
	if err := rr.st.DB().Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	rr.memberID, rr.adminID = member.ID, admin.ID
	rr.memberWrite = mintAs(t, rr.tokenRig, rr.member, "write")
	return rr
}

// restrict publishes rows binding the default tenant: every account may
// read deployments, nodes and the extensions' items; the member only
// deployments, and nothing of either extension; the administrator's own
// rows allow nothing.
func (rr *restrictionRig) restrict() {
	rr.restrictions.Store(auth.NewActionRestrictions([]auth.RestrictionRow{
		{TenantID: 1, Allow: []string{"deployments.read", "nodes.read"}},
		{TenantID: 1, Extension: "fake", Allow: []string{"fake.read"}},
		{TenantID: 1, Extension: "acme_fake", Allow: []string{"acme_fake.read"}},
		{TenantID: 1, UserID: rr.memberID, Allow: []string{"deployments.read"}},
		{TenantID: 1, UserID: rr.memberID, Extension: "fake"},
		{TenantID: 1, UserID: rr.memberID, Extension: "acme_fake"},
		{TenantID: 1, UserID: rr.adminID},
		{TenantID: 1, UserID: rr.adminID, Extension: "fake"},
	}))
}

// The one check answers core, compiled and plugin routes alike: a
// restricted action is 403 ACTION_NOT_ALLOWED naming it (and its
// extension), whether the member calls with a session or a platform token;
// a missing level is still ADMINISTRATOR_REQUIRED; the hidden feature's 404
// comes before the restriction's 403; the platform administrator is never
// bound; and the plugin is not called for a refused request.
//
//	go test -tags tenantguard -run TestActionRestrictionsBindEveryKindOfRoute ./internal/server/api/
func TestActionRestrictionsBindEveryKindOfRoute(t *testing.T) {
	rr := newRestrictionRig(t)
	type answer struct {
		status    int
		code      string
		action    string
		extension string
	}
	ok := answer{status: 0}
	cases := []struct {
		name, bearer, method, path string
		want                       answer
	}{
		{"member reads deployments", rr.member, "GET", "/api/v1/deployments", ok},
		{"member's token reads deployments", rr.memberWrite, "GET", "/api/v1/deployments", ok},
		{"member reads nodes", rr.member, "GET", "/api/v1/nodes", answer{403, ErrorActionNotAllowed, "nodes.read", ""}},
		{"member's token reads nodes", rr.memberWrite, "GET", "/api/v1/nodes", answer{403, ErrorActionNotAllowed, "nodes.read", ""}},
		{"member creates a deployment", rr.member, "POST", "/api/v1/deployments", answer{403, ErrorActionNotAllowed, "deployments.create", ""}},
		{"member lists accounts", rr.member, "GET", "/api/v1/users", answer{403, ErrorAdministratorRequired, "", ""}},
		{"member, compiled read", rr.member, "GET", "/api/v1/x/fake/items", answer{403, ErrorActionNotAllowed, "fake.read", "fake"}},
		{"member, compiled hidden", rr.member, "GET", "/api/v1/x/fake/hidden", answer{404, "FEATURE_UNAVAILABLE", "", ""}},
		{"member, compiled administrator's route", rr.member, "POST", "/api/v1/x/fake/admin", answer{403, ErrorAdministratorRequired, "", ""}},
		{"member, plugin read", rr.member, "GET", "/api/v1/x/acme_fake/items", answer{403, ErrorActionNotAllowed, "acme_fake.read", "acme_fake"}},
		{"member's token, plugin read", rr.memberWrite, "GET", "/api/v1/x/acme_fake/items", answer{403, ErrorActionNotAllowed, "acme_fake.read", "acme_fake"}},
		{"member, plugin hidden", rr.member, "GET", "/api/v1/x/acme_fake/hidden", answer{404, "FEATURE_UNAVAILABLE", "", ""}},
		{"admin lists accounts", rr.session, "GET", "/api/v1/users", ok},
		{"admin reads nodes", rr.session, "GET", "/api/v1/nodes", ok},
		{"admin's token reads nodes", rr.write, "GET", "/api/v1/nodes", ok},
		{"admin, compiled write", rr.session, "POST", "/api/v1/x/fake/items", ok},
		{"admin, compiled administrator's route", rr.session, "POST", "/api/v1/x/fake/admin", ok},
		{"admin, plugin write", rr.session, "POST", "/api/v1/x/acme_fake/items", ok},
	}
	// Before any row, and with rows: nothing is refused for a restriction
	// before, every case answers its own way after.
	before := map[string]*httptest.ResponseRecorder{}
	for _, c := range cases {
		before[c.name] = rr.do(c.bearer, c.method, c.path, "")
		if code := codeOfBody(before[c.name]); code == ErrorActionNotAllowed {
			t.Fatalf("%s without rows: %d %s", c.name, before[c.name].Code, before[c.name].Body)
		}
	}
	rr.restrict()
	for _, c := range cases {
		calls := rr.dyn.calls.Load()
		rec := rr.do(c.bearer, c.method, c.path, "")
		if c.want == ok {
			if rec.Code != before[c.name].Code || codeOfBody(rec) != codeOfBody(before[c.name]) {
				t.Errorf("%s: %d %s, want the unrestricted %d %s", c.name, rec.Code, rec.Body, before[c.name].Code, before[c.name].Body)
			}
			continue
		}
		if rec.Code != c.want.status || codeOfBody(rec) != c.want.code {
			t.Errorf("%s: %d %s, want %d %s", c.name, rec.Code, rec.Body, c.want.status, c.want.code)
			continue
		}
		if strings.Contains(c.path, "/acme_fake/") && rr.dyn.calls.Load() != calls {
			t.Errorf("%s: the plugin was called for a refused request", c.name)
		}
		if c.want.code != ErrorActionNotAllowed {
			continue
		}
		_, params := refusalOf(t, rec)
		want := map[string]any{"action": c.want.action}
		if c.want.extension != "" {
			want["extension"] = c.want.extension
		}
		if len(params) != len(want) || params["action"] != want["action"] || params["extension"] != want["extension"] {
			t.Errorf("%s: params %v, want %v", c.name, params, want)
		}
	}
	// The assistant reading as the restricted member a plugin route it does
	// not read is told 404 by the assistant rule, before the action's 403,
	// as on a compiled route.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/x/acme_fake/items", nil)
	req.Header.Set("Authorization", "Bearer "+rr.member)
	req = req.WithContext(context.WithValue(req.Context(), assistantReadKey{}, true))
	if rec := serve(rr.h, req); rec.Code != http.StatusNotFound || codeOfBody(rec) != "NOT_FOUND" {
		t.Errorf("the assistant's read of a plugin route it does not read = %d %s, want 404", rec.Code, rec.Body)
	}
	// The console's action set follows: the member's is what its rows and
	// the tenant's leave of its ceiling; the administrator's is every
	// action.
	rec := rr.do(rr.member, "GET", "/api/v1/console/manifest", "")
	if !strings.Contains(rec.Body.String(), `"actions":["deployments.read"]}`) {
		t.Fatalf("the restricted member's manifest = %s", rec.Body)
	}
	rec = rr.do(rr.session, "GET", "/api/v1/console/manifest", "")
	if !strings.HasSuffix(strings.TrimSpace(rec.Body.String()), `"actions":`+actionsJSON(0)+`}`) {
		t.Fatalf("the administrator's manifest = %s", rec.Body)
	}
	// Rows withdrawn, the answers are the unrestricted ones again.
	rr.restrictions.Store(nil)
	for _, c := range cases {
		rec := rr.do(c.bearer, c.method, c.path, "")
		if rec.Code != before[c.name].Code || codeOfBody(rec) != codeOfBody(before[c.name]) {
			t.Errorf("%s after the rows went: %d %s, want %d", c.name, rec.Code, rec.Body, before[c.name].Code)
		}
	}
}

// A handler's second action and a DTO's action field ask the same check:
// a restricted member's canRequest is false, and so is its key listing of
// every account's keys (apikeys.manage_all is an administrator's anyway).
func TestSecondActionsAskTheRestrictions(t *testing.T) {
	r := auth.NewActionRestrictions([]auth.RestrictionRow{{TenantID: 1, UserID: 7, Allow: []string{"deployments.read"}}})
	member := auth.Claims{UserID: 7, Role: "user", Restrictions: r}
	if canRequest(requestAs(http.MethodGet, member), auth.ActionDeploymentsDelete) {
		t.Fatal("a restricted member may request a delete")
	}
	free := auth.Claims{UserID: 8, Role: "user", Restrictions: r}
	if !canRequest(requestAs(http.MethodGet, free), auth.ActionDeploymentsDelete) {
		t.Fatal("an unbound member may not request a delete")
	}
	rec := httptest.NewRecorder()
	a := &apiHandlers{}
	if a.requireAction(rec, requestAs(http.MethodPost, member), auth.ActionNodesUpdate) || rec.Code != http.StatusForbidden || codeOfBody(rec) != ErrorActionNotAllowed {
		t.Fatalf("a second action of a restricted member = %d %s", rec.Code, rec.Body)
	}
}

// The check on every core route reads the identity and the snapshot it
// carries and answers with map lookups: nothing is allocated on the allow
// path, with rows in force for the caller (ADR 0101 decision 6).
//
//	go test -tags tenantguard -run TestTheRouteChecksAllocateNothing ./internal/server/api/
func TestTheRouteChecksAllocateNothing(t *testing.T) {
	r := auth.NewActionRestrictions([]auth.RestrictionRow{
		{TenantID: 1, Allow: []string{"deployments.read", "nodes.read"}},
		{TenantID: 1, UserID: 7, Allow: []string{"deployments.read"}},
		{TenantID: 1, UserID: 7, Extension: "fake", Allow: []string{"fake.read"}},
	})
	noop := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	core := actionGuard(auth.ActionDeploymentsRead, noop)
	ext := extensionActionGuard("fake", "fake.read", actionNotAllowed("fake.read", "fake"), noop)
	member := requestAs(http.MethodGet, auth.Claims{UserID: 7, Role: "user", Restrictions: r})
	admin := requestAs(http.MethodGet, auth.Claims{UserID: 1, Role: auth.RoleAdmin, Restrictions: r})
	w := discardWriter{}
	if n := testing.AllocsPerRun(500, func() {
		core.ServeHTTP(w, member)
		core.ServeHTTP(w, admin)
		ext.ServeHTTP(w, member)
	}); n != 0 {
		t.Fatalf("the allow path allocates %v times", n)
	}
	// The refusal is built with the route, not per request.
	rec := httptest.NewRecorder()
	actionGuard(auth.ActionNodesRead, noop).ServeHTTP(rec, member)
	if rec.Code != http.StatusForbidden || codeOfBody(rec) != ErrorActionNotAllowed {
		t.Fatalf("refusal = %d %s", rec.Code, rec.Body)
	}
}

// discardWriter is a ResponseWriter that allocates nothing.
type discardWriter struct{}

func (discardWriter) Header() http.Header         { return nil }
func (discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (discardWriter) WriteHeader(int)             {}

// The enrollment listener checks server.configure without the action
// restrictions: that action is a platform administrator's of platform
// scope, so the only callers its ceiling passes are platform
// administrators, whom no restriction binds; every other caller is refused
// by the ceiling whatever the rows. This holds while the action is what it
// is, so a change of its scope or level fails here.
func TestEnrollmentActionIsAnExemptCallersAlone(t *testing.T) {
	act := auth.ActionServerConfigure
	if act.Scope() != auth.ScopePlatform || act.Level() != auth.LevelAdmin {
		t.Fatalf("server.configure is %v %v; the enrollment listener must then read the restrictions", act.Scope(), act.Level())
	}
	everything := auth.NewActionRestrictions([]auth.RestrictionRow{{TenantID: 1}, {TenantID: 1, UserID: 1}, {TenantID: 2}})
	for _, c := range []auth.Claims{
		{UserID: 1, Role: auth.RoleAdmin}, {UserID: 2, Role: "user"}, {UserID: 3, Role: auth.RoleAdmin, TenantID: 2}, {UserID: 4, Role: "user", TenantID: 2},
	} {
		without := c.Decide(act)
		c.Restrictions = everything
		if with := c.Decide(act); with != without {
			t.Fatalf("%+v: %v with every action restricted, %v without", c, with, without)
		}
	}
}

// Without the identity managementAuth resolves, the extension routes'
// restriction check lets nothing through, as a core route's does.
func TestExtensionActionGuardWithoutAnIdentityIsUnauthenticated(t *testing.T) {
	rec := httptest.NewRecorder()
	extensionActionGuard("fake", "fake.read", actionNotAllowed("fake.read", "fake"), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("served without an identity")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/x/fake/items", nil))
	if rec.Code != http.StatusUnauthorized || codeOfBody(rec) != ErrorAuthenticationRequired {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
