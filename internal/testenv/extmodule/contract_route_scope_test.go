package extmodule

import (
	"net/http"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A compiled module's routes declare no scope yet, so each is an action of
// platform scope (ADR 0101 decision 7): an account outside the default
// tenant, administrator or member, is refused 403 ACTION_NOT_ALLOWED naming
// the route's action and the module, by session or platform token alike,
// while the default tenant's member still reaches the routes any signed-in
// user may call. The core routes of tenant scope answer the same account.
//
//	go test -tags tenantguard -run TestModuleRoutesRefuseCallersOutsideTheDefaultTenant ./internal/testenv/extmodule/
func TestModuleRoutesRefuseCallersOutsideTheDefaultTenant(t *testing.T) {
	gate := &gateModule{name: "gatekeeper", routes: true}
	sv := newGateSite(t, gate).boot()
	st := sv.a.Store()
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "branch", Name: "Branch"}).Error; err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{}
	for _, u := range []struct{ name, role string }{{"carol", auth.RoleAdmin}, {"dave", "user"}} {
		hash, err := auth.HashPassword(memberPassword)
		if err != nil {
			t.Fatal(err)
		}
		account := store.User{TenantID: 2, Username: u.name, Role: u.role, PasswordHash: hash}
		if err := st.DB().Create(&account).Error; err != nil {
			t.Fatal(err)
		}
		token, row, err := st.InTenant(2).CreatePlatformToken(account.ID, u.name+"-ci", store.PlatformTokenWrite, nil)
		if err != nil || row.TenantID != 2 {
			t.Fatalf("token for %s = %+v, %v", u.name, row, err)
		}
		tokens[u.name] = token
	}

	for who, bearer := range tokens {
		for _, c := range []struct{ method, path, want string }{
			{http.MethodGet, "/api/v1/x/gatekeeper/items", "403 ACTION_NOT_ALLOWED gatekeeper.read@gatekeeper"},
			{http.MethodPost, "/api/v1/x/gatekeeper/items", "403 ACTION_NOT_ALLOWED gatekeeper.write@gatekeeper"},
			{http.MethodGet, "/api/v1/nodes", "403 ACTION_NOT_ALLOWED nodes.read"},
			{http.MethodGet, "/api/v1/deployments", "200 -"},
		} {
			if got := sv.answer(t, bearer, c.method, c.path); got != c.want {
				t.Errorf("%s of tenant 2: %s %s = %s, want %s", who, c.method, c.path, got, c.want)
			}
		}
	}
	for _, c := range []struct{ bearer, method, path, want string }{
		{sv.member, http.MethodGet, "/api/v1/x/gatekeeper/items", "204 -"},
		{sv.member, http.MethodPost, "/api/v1/x/gatekeeper/items", "204 -"},
		{sv.admin, http.MethodGet, "/api/v1/x/gatekeeper/items", "204 -"},
	} {
		if got := sv.answer(t, c.bearer, c.method, c.path); got != c.want {
			t.Errorf("default tenant: %s %s = %s, want %s", c.method, c.path, got, c.want)
		}
	}
}
