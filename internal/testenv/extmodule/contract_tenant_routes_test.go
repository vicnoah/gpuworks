package extmodule

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// scopedModule mounts a member and an administrator route of tenant scope
// and a route that declares no scope; each records the tenant of the
// caller it served (auth.ClaimsFrom).
type scopedModule struct {
	name   string
	host   *app.Host
	served atomic.Uint64
}

func (m *scopedModule) Name() string { return m.name }

func (m *scopedModule) Init(_ context.Context, h *app.Host) error {
	m.host = h
	h.MountAPI(m)
	return nil
}

func (m *scopedModule) Routes(mt api.Mounter) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, found := auth.ClaimsFrom(r.Context()); found {
			m.served.Store(uint64(c.TenantID))
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mt.Handle(api.RouteSpec{Method: http.MethodGet, Pattern: "/x/" + m.name + "/mine", Action: m.name + ".read", Community: true, Scope: api.RouteScopeTenant}, ok)
	mt.Handle(api.RouteSpec{Method: http.MethodPost, Pattern: "/x/" + m.name + "/mine", Access: api.AccessAdmin, Action: m.name + ".manage", Community: true, Scope: api.RouteScopeTenant}, ok)
	mt.Handle(api.RouteSpec{Method: http.MethodGet, Pattern: "/x/" + m.name + "/fleet", Action: m.name + ".fleet", Community: true}, ok)
}

// secondTenantTokens creates tenant 2 ("branch") with the administrator
// carol and the member dave, and returns a platform token of each.
func secondTenantTokens(t *testing.T, st *store.Store) map[string]string {
	t.Helper()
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
		token, _, err := st.InTenant(2).CreatePlatformToken(account.ID, u.name+"-ci", store.PlatformTokenWrite, nil)
		if err != nil {
			t.Fatal(err)
		}
		tokens[u.name] = token
	}
	return tokens
}

// A compiled module's route of tenant scope (api.RouteSpec.Scope) answers an
// account of any tenant within the route's level, and the handler learns
// the caller's tenant from the claims, so it can serve that tenant's data
// only (ADR 0101 decision 7). A member of tenant 2 is refused an
// administrator's route for the level alone, ADMINISTRATOR_REQUIRED; a route
// that declares no scope stays closed to tenant 2. The route inventory
// names the scope of a tenant route only, so every other line is as before.
//
//	go test -tags tenantguard -run TestAModuleRouteOfTenantScopeAnswersEveryTenant ./internal/testenv/extmodule/
func TestAModuleRouteOfTenantScopeAnswersEveryTenant(t *testing.T) {
	mod := &scopedModule{name: "scoped"}
	sv := newGateSite(t, mod).boot()
	tokens := secondTenantTokens(t, sv.a.Store())
	for _, c := range []struct {
		who, bearer, method, path, want string
		tenant                          uint64
	}{
		{"carol", tokens["carol"], http.MethodGet, "/api/v1/x/scoped/mine", "204 -", 2},
		{"carol", tokens["carol"], http.MethodPost, "/api/v1/x/scoped/mine", "204 -", 2},
		{"dave", tokens["dave"], http.MethodGet, "/api/v1/x/scoped/mine", "204 -", 2},
		{"dave", tokens["dave"], http.MethodPost, "/api/v1/x/scoped/mine", "403 ADMINISTRATOR_REQUIRED", 0},
		{"carol", tokens["carol"], http.MethodGet, "/api/v1/x/scoped/fleet", "403 ACTION_NOT_ALLOWED scoped.fleet@scoped", 0},
		{"the default member", sv.member, http.MethodGet, "/api/v1/x/scoped/mine", "204 -", 1},
		{"the default member", sv.member, http.MethodPost, "/api/v1/x/scoped/mine", "403 ADMINISTRATOR_REQUIRED", 0},
		{"the default admin", sv.admin, http.MethodGet, "/api/v1/x/scoped/fleet", "204 -", 1},
	} {
		mod.served.Store(0)
		if got := sv.answer(t, c.bearer, c.method, c.path); got != c.want {
			t.Fatalf("%s: %s %s = %s, want %s", c.who, c.method, c.path, got, c.want)
		}
		if got := mod.served.Load(); got != c.tenant {
			t.Fatalf("%s: %s %s served tenant %d, want %d", c.who, c.method, c.path, got, c.tenant)
		}
	}
	routes, err := sv.a.RouteInventory()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"GET /api/v1/x/scoped/mine [access=read] [scope=tenant] [action=scoped.read] [community]":     true,
		"POST /api/v1/x/scoped/mine [access=admin] [scope=tenant] [action=scoped.manage] [community]": true,
		"GET /api/v1/x/scoped/fleet [access=read] [action=scoped.fleet] [community]":                  true,
	}
	for _, line := range routes {
		delete(want, line)
	}
	if len(want) != 0 {
		t.Fatalf("route inventory lacks %v", want)
	}
}

// A module reads the tenants through its host: every tenant in creation
// order, page by page, and one tenant by its slug. A bad limit, an unknown
// slug and a read that fails are errors the module tells apart.
//
//	go test -tags tenantguard -run TestAModuleReadsTheTenantsFromTheHost ./internal/testenv/extmodule/
func TestAModuleReadsTheTenantsFromTheHost(t *testing.T) {
	mod := &scopedModule{name: "scoped"}
	sv := newGateSite(t, mod).boot()
	st := sv.a.Store()
	for _, tn := range []store.Tenant{{ID: 2, Slug: "branch", Name: "Branch"}, {ID: 3, Slug: "lab", Name: "Lab"}} {
		if err := st.DB().Create(&tn).Error; err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	var slugs []string
	pages := 0
	for cursor := store.TenantID(0); ; pages++ {
		page, err := mod.host.Tenants(ctx, cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, tn := range page.Tenants {
			slugs = append(slugs, tn.Slug)
		}
		if page.Next == 0 {
			break
		}
		cursor = page.Next
	}
	if pages != 1 || len(slugs) != 3 || slugs[1] != "branch" || slugs[2] != "lab" {
		t.Fatalf("walked %v in %d further pages, want the default tenant, branch and lab in 1", slugs, pages)
	}
	if _, err := mod.host.Tenants(ctx, 0, store.MaxTenantReadBatch+1); !errors.Is(err, store.ErrTenantReadBatch) {
		t.Fatalf("limit 501 = %v, want ErrTenantReadBatch", err)
	}
	lab, err := mod.host.TenantBySlug(ctx, "lab")
	if err != nil || lab.ID != 3 || lab.Name != "Lab" {
		t.Fatalf("lab = %+v, %v", lab, err)
	}
	if _, err := mod.host.TenantBySlug(ctx, "nobody"); !errors.Is(err, store.ErrTenantNotFound) {
		t.Fatalf("unknown slug = %v, want ErrTenantNotFound", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := mod.host.TenantBySlug(cancelled, "lab"); err == nil || errors.Is(err, store.ErrTenantNotFound) {
		t.Fatalf("a failed read = %v, want the failure, not a missing tenant", err)
	}
	if _, err := mod.host.Tenants(cancelled, 0, 2); err == nil {
		t.Fatal("a failed page read answered")
	}
}
