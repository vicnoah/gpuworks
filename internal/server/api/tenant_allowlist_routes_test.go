package api

import (
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestEveryCoreRouteHoldsAnotherTenantToTheAllowlist' ./internal/server/api/

// tenantSession is a login session of a new account of tenant with role.
func tenantSession(t *testing.T, rig *tokenRig, tenant store.TenantID, username, role string) string {
	t.Helper()
	u := store.User{TenantID: tenant, Username: username, Role: role}
	if err := rig.st.DB().Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	_, session, err := rig.st.CreateManagementSession(&u, time.Hour, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	token, err := rig.signer.Sign(auth.Claims{UserID: u.ID, Username: u.Username, Role: role, SessionID: session.TokenHash, TenantID: uint(tenant)})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// Every core route, the whole inventory and not a sample, answers an
// administrator and a member of tenant 2 by the tenant action allowlist
// (ADR 0136 "后果"): a route whose action is not on it answers 403
// ACTION_NOT_ALLOWED to both, before the level; a route whose action is on
// it never answers ACTION_NOT_ALLOWED. The routes without an action
// (routesWithoutAction) answer as their own rule says and are not asked.
func TestEveryCoreRouteHoldsAnotherTenantToTheAllowlist(t *testing.T) {
	rig := newTokenRig(t, withEveryCoreMount)
	t.Cleanup(func() { _ = rig.st.Close() })
	if err := rig.st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	asked, closed := 0, 0
	for _, route := range inventoryRoutes(t, rig.h) {
		method, pattern := route[0], route[1]
		act, ok := coreRouteAction(method, pattern)
		if !ok {
			if !routeTakesNoAction(method, pattern) && strings.HasPrefix(pattern, "/api/v1/") {
				t.Errorf("%s %s has no action and is not on the list of routes without one", method, pattern)
			}
			continue
		}
		asked++
		want := "403 " + ErrorActionNotAllowed
		if !auth.OpenToTenants(act) {
			closed++
		}
		for _, role := range []string{auth.RoleAdmin, "user"} {
			// A session per request, so no route (a sign-out) ends the next one's.
			got := routeAnswer(t, rig, tenantSession(t, rig, 2, "t2-"+role+"-"+itoa(uint(asked)), role), method, pattern)
			if auth.OpenToTenants(act) {
				if strings.HasSuffix(got, " "+ErrorActionNotAllowed) {
					t.Errorf("tenant 2 %s on %s %s (%s, on the allowlist) = %s", role, method, pattern, act, got)
				}
				continue
			}
			if got != want {
				t.Errorf("tenant 2 %s on %s %s (%s, not on the allowlist) = %s, want %s", role, method, pattern, act, got, want)
			}
		}
	}
	if asked == 0 || closed == 0 || closed == asked {
		t.Fatalf("asked %d routes, %d of them closed to tenant 2: the inventory was not read", asked, closed)
	}
}
