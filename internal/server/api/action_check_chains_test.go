package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/auth"
)

// A compiled module's administrator route refuses a caller outside its
// ceiling with ACTION_NOT_ALLOWED naming the action the route names or, for
// one that names none, <extension>.<method in lower case> (ADR 0101
// decision 7's transition), never an empty action.
func TestExtensionRouteActionIsNamedOrTheMethod(t *testing.T) {
	for _, tc := range []struct {
		spec RouteSpec
		want string
	}{
		{RouteSpec{Method: http.MethodPost, Pattern: "/x/acme/jobs", Action: "acme.jobs_create"}, "acme.jobs_create"},
		{RouteSpec{Method: http.MethodPost, Pattern: "/x/acme/jobs"}, "acme.post"},
		{RouteSpec{Method: http.MethodDelete, Pattern: "/x/acme/jobs/{id}"}, "acme.delete"},
	} {
		if got := extensionRouteAction("acme", tc.spec); got != tc.want {
			t.Errorf("%s %s: action %q, want %q", tc.spec.Method, tc.spec.Pattern, got, tc.want)
		}
		refusal := actionNotAllowed(extensionRouteAction("acme", tc.spec), "acme")
		rec := httptest.NewRecorder()
		ceilingGuard(auth.ScopePlatform, auth.LevelAdmin, func(*http.Request) error { return refusal }, http.NotFoundHandler()).
			ServeHTTP(rec, requestAs(tc.spec.Method, auth.Claims{Role: auth.RoleAdmin, TenantID: 2}))
		if code, params := refusalOf(t, rec); rec.Code != http.StatusForbidden || code != ErrorActionNotAllowed || params["action"] != tc.want || params["extension"] != "acme" {
			t.Errorf("%s %s: %d %s", tc.spec.Method, tc.spec.Pattern, rec.Code, rec.Body)
		}
	}
}

// The enrollment listener's invitation asks the ceiling for server.configure
// with the session it reads from the store: the platform administrator is
// let through, a member meets ADMINISTRATOR_REQUIRED and a request without
// a live session 401. (An account of another tenant has no session yet: its
// credential reads as missing until ADR 0094 step 3.)
func TestEnrollmentInvitationAsksTheCeiling(t *testing.T) {
	rig := newTokenRig(t)
	t.Cleanup(func() { _ = rig.st.Close() })
	member, err := managementSessionTestToken(t, rig.st, rig.signer, auth.Claims{Username: "enroll-member", Role: "user"})
	if err != nil {
		t.Fatal(err)
	}
	guard := enrollmentAction(rig.st, rig.signer, auth.ActionServerConfigure)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		name, bearer string
		status       int
		code         string
	}{
		{"platform administrator", rig.session, http.StatusNoContent, ""},
		{"member", member, http.StatusForbidden, ErrorAdministratorRequired},
		{"anonymous", "", http.StatusUnauthorized, ErrorAuthenticationRequired},
		{"not a session", "not-a-token", http.StatusUnauthorized, ErrorAuthenticationRequired},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/cluster/invitations", nil)
		if tc.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+tc.bearer)
		}
		rec := httptest.NewRecorder()
		guard.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.status)
		}
		if tc.code == "" {
			continue
		}
		if code, params := refusalOf(t, rec); code != tc.code || len(params) != 0 {
			t.Fatalf("%s: code %s %v, want %s", tc.name, code, params, tc.code)
		}
	}
}

// A long-lived stream asks the ceiling again each time it re-authenticates:
// the terminal (nodes.terminal, an administrator's of platform scope) stays
// open to the platform administrator only, and a stream that takes no
// action stays open to every caller.
func TestStreamsAskTheCeilingAgain(t *testing.T) {
	for _, tc := range []struct {
		claims auth.Claims
		act    auth.Action
		want   bool
	}{
		{auth.Claims{Role: auth.RoleAdmin, TenantID: auth.DefaultTenantID}, auth.ActionNodesTerminal, true},
		{auth.Claims{Role: "user", TenantID: auth.DefaultTenantID}, auth.ActionNodesTerminal, false},
		{auth.Claims{Role: auth.RoleAdmin, TenantID: 2}, auth.ActionNodesTerminal, false},
		{auth.Claims{Role: "user", TenantID: 2}, auth.NoAction, true},
	} {
		if got := streamMay(tc.claims, tc.act); got != tc.want {
			t.Errorf("%+v %s: %t, want %t", tc.claims, tc.act, got, tc.want)
		}
	}
}

// The route check is bound only where core routes are registered through
// coreRoutes, under /api/v1: an action on a route outside it would never be
// checked, so the table has none.
func TestEveryRouteActionIsUnderTheManagementAPI(t *testing.T) {
	for key := range coreRouteActions {
		_, pattern, _ := strings.Cut(key, " ")
		if !strings.HasPrefix(pattern, "/api/v1/") {
			t.Errorf("%s names an action outside /api/v1", key)
		}
	}
}
