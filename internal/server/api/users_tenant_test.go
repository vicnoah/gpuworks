package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestAccountRoutes(ActInTheCallersTenant|TakeTheTenantFromAPlatformAdministratorOnly)' ./internal/server/api/

// usersTenantRig is a router with a second tenant: the default tenant has
// its administrator (id 1) and a member alice; tenant 2 has an
// administrator boss and a member worker, each with a session cookie.
type usersTenantRig struct {
	st                    *store.Store
	router                http.Handler
	alice, boss, worker   *store.User
	admin, bossC, aliceC  *http.Cookie
	workerLink, aliceLink uint
}

func newUsersTenantRig(t *testing.T) usersTenantRig {
	t.Helper()
	st, _, router := newSessionRouter(t)
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	rig := usersTenantRig{st: st, router: router}
	rig.alice = createAccount(t, st, store.DefaultTenantID, "alice", "user")
	rig.boss = createAccount(t, st, 2, "boss", auth.RoleAdmin)
	rig.worker = createAccount(t, st, 2, "worker", "user")
	admin, err := st.UserByID(1)
	if err != nil {
		t.Fatal(err)
	}
	rig.admin = sessionCookie(t, st, admin)
	rig.bossC = sessionCookie(t, st, rig.boss)
	rig.aliceC = sessionCookie(t, st, rig.alice)
	for _, l := range []struct {
		tenant store.TenantID
		user   uint
		into   *uint
	}{{2, rig.worker.ID, &rig.workerLink}, {store.DefaultTenantID, rig.alice.ID, &rig.aliceLink}} {
		link, err := st.InTenant(l.tenant).LinkIdentity(l.user, "acme", "corp:"+itoa(l.user))
		if err != nil {
			t.Fatal(err)
		}
		*l.into = link.ID
	}
	return rig
}

func createAccount(t *testing.T, st *store.Store, tenant store.TenantID, username, role string) *store.User {
	t.Helper()
	hash, err := auth.HashPassword("tenant-account-password-2026")
	if err != nil {
		t.Fatal(err)
	}
	u := store.User{TenantID: tenant, Username: username, Role: role, PasswordHash: hash}
	if err := st.DB().Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	return &u
}

func sessionCookie(t *testing.T, st *store.Store, u *store.User) *http.Cookie {
	t.Helper()
	raw, _, err := st.CreateManagementSession(u, time.Hour, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: managementCookie, Value: raw}
}

// accountRoute is one /api/v1/users… route with a body it takes.
type accountRoute struct {
	method, pattern, body string
	act                   auth.Action
}

// accountRoutes are every route of users.read and users.manage that names
// an account, in the order a test may call them on one account: the state
// writes leave it as it was.
var accountRoutes = []accountRoute{
	{http.MethodGet, "/api/v1/users/{id}/identities", "", auth.ActionUsersRead},
	{http.MethodPost, "/api/v1/users/{id}/disable", "", auth.ActionUsersManage},
	{http.MethodPost, "/api/v1/users/{id}/enable", "", auth.ActionUsersManage},
	{http.MethodPost, "/api/v1/users/{id}/lock", `{"reason":"admin"}`, auth.ActionUsersManage},
	{http.MethodPost, "/api/v1/users/{id}/unlock", "", auth.ActionUsersManage},
	{http.MethodPost, "/api/v1/users/{id}/revoke-api-keys", "", auth.ActionUsersManage},
	{http.MethodPut, "/api/v1/users/{id}/display-name", `{"display_name":"Renamed"}`, auth.ActionUsersManage},
	{http.MethodPost, "/api/v1/users/{id}/identities", `{"source":"acme","subject":"corp:added"}`, auth.ActionUsersManage},
	{http.MethodDelete, "/api/v1/users/{id}/identities/{identityID}", "", auth.ActionUsersManage},
}

func (c accountRoute) path(user, link uint, query string) string {
	p := strings.NewReplacer("{id}", itoa(user), "{identityID}", itoa(link)).Replace(c.pattern)
	if query != "" {
		p += "?" + query
	}
	return p
}

// listedUsernames is the usernames GET /api/v1/users answered, sorted.
func listedUsernames(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	var page struct {
		Items []struct {
			Username string `json:"username"`
		} `json:"items"`
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /users = %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(page.Items))
	for _, it := range page.Items {
		out = append(out, it.Username)
	}
	sort.Strings(out)
	return out
}

// accountRow is what a write could change on an account, read in its
// tenant.
func accountRow(t *testing.T, st *store.Store, tenant store.TenantID, id uint) string {
	t.Helper()
	u, err := st.InTenant(tenant).UserByID(id)
	if err != nil {
		t.Fatal(err)
	}
	links, err := st.InTenant(tenant).ExternalIdentities(id)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal([]any{u.DisplayName, u.Role, u.DisabledAt, u.LockedAt, u.LockReason, len(links), u.UpdatedAt})
	return string(b)
}

// A tenant administrator's account routes act in its own tenant (ADR 0094
// decision 4, ADR 0136 decision 1): the list holds only its tenant's
// accounts, every route that names a default-tenant account answers 404 as
// for a missing one and changes nothing, and the same routes on an
// account of its own tenant do what they say.
func TestAccountRoutesActInTheCallersTenant(t *testing.T) {
	rig := newUsersTenantRig(t)
	if got := listedUsernames(t, tenantRequest(rig.router, http.MethodGet, "/api/v1/users", rig.bossC, "")); !reflect.DeepEqual(got, []string{"boss", "worker"}) {
		t.Fatalf("tenant 2's list = %v, want boss and worker", got)
	}
	if got := listedUsernames(t, tenantRequest(rig.router, http.MethodGet, "/api/v1/users", rig.admin, "")); !reflect.DeepEqual(got, []string{"admin", "alice"}) {
		t.Fatalf("the default tenant's list = %v, want admin and alice", got)
	}
	before := accountRow(t, rig.st, store.DefaultTenantID, rig.alice.ID)
	for _, c := range accountRoutes {
		rec := tenantRequest(rig.router, c.method, c.path(rig.alice.ID, rig.aliceLink, ""), rig.bossC, c.body)
		want := `{"code":"USER_NOT_FOUND","error":"no account has this id","params":{"id":` + itoa(rig.alice.ID) + `}}`
		if c.pattern == "/api/v1/users/{id}/identities/{identityID}" {
			want = `{"code":"EXTERNAL_IDENTITY_NOT_FOUND","error":"no external identity of this account has this id","params":{"id":` + itoa(rig.aliceLink) + `}}`
		}
		if rec.Code != http.StatusNotFound || rec.Body.String() != want+"\n" {
			t.Errorf("boss %s on alice = %d %s, want 404 %s", c.pattern, rec.Code, rec.Body, want)
		}
	}
	if after := accountRow(t, rig.st, store.DefaultTenantID, rig.alice.ID); after != before {
		t.Fatalf("alice after tenant 2's calls = %s, want %s", after, before)
	}
	for _, c := range accountRoutes {
		rec := tenantRequest(rig.router, c.method, c.path(rig.worker.ID, rig.workerLink, ""), rig.bossC, c.body)
		if rec.Code >= 300 {
			t.Errorf("boss %s on worker = %d %s, want success", c.pattern, rec.Code, rec.Body)
		}
	}
	worker, err := rig.st.InTenant(2).UserByID(rig.worker.ID)
	if err != nil || worker.DisplayName != "Renamed" || worker.DisabledAt != nil || worker.LockedAt != nil {
		t.Fatalf("worker after boss's calls = %+v, %v", worker, err)
	}
}

// ?tenant_id= is a platform administrator's only (ADR 0136 decision 2): it
// makes the request read and write that tenant's accounts without changing
// the caller's own; from a tenant administrator it is 403
// ACTION_NOT_ALLOWED naming the route's action on every route, its own
// tenant's id included; a value that names no tenant is 404
// TENANT_NOT_FOUND. A member is refused for its level before the parameter
// is read.
func TestAccountRoutesTakeTheTenantFromAPlatformAdministratorOnly(t *testing.T) {
	rig := newUsersTenantRig(t)
	for query, want := range map[string][]string{"tenant_id=2": {"boss", "worker"}, "tenant_id=1": {"admin", "alice"}} {
		if got := listedUsernames(t, tenantRequest(rig.router, http.MethodGet, "/api/v1/users?"+query, rig.admin, "")); !reflect.DeepEqual(got, want) {
			t.Fatalf("the platform administrator's list with %s = %v, want %v", query, got, want)
		}
	}
	for _, c := range accountRoutes {
		rec := tenantRequest(rig.router, c.method, c.path(rig.worker.ID, rig.workerLink, "tenant_id=2"), rig.admin, c.body)
		if rec.Code >= 300 {
			t.Errorf("the platform administrator's %s on worker with tenant_id=2 = %d %s, want success", c.pattern, rec.Code, rec.Body)
		}
		without := tenantRequest(rig.router, c.method, c.path(rig.worker.ID, rig.workerLink, ""), rig.admin, c.body)
		if without.Code != http.StatusNotFound {
			t.Errorf("the platform administrator's %s on worker without tenant_id = %d %s, want 404", c.pattern, without.Code, without.Body)
		}
	}
	if worker, err := rig.st.InTenant(2).UserByID(rig.worker.ID); err != nil || worker.DisplayName != "Renamed" {
		t.Fatalf("worker after the platform administrator's calls = %+v, %v", worker, err)
	}

	missing := map[string]string{
		"tenant_id=3":             `{"code":"TENANT_NOT_FOUND","error":"no tenant has this id","params":{"tenant_id":3}}`,
		"tenant_id=":              `{"code":"TENANT_NOT_FOUND","error":"no tenant has this id"}`,
		"tenant_id=0":             `{"code":"TENANT_NOT_FOUND","error":"no tenant has this id"}`,
		"tenant_id=02":            `{"code":"TENANT_NOT_FOUND","error":"no tenant has this id"}`,
		"tenant_id=-2":            `{"code":"TENANT_NOT_FOUND","error":"no tenant has this id"}`,
		"tenant_id=second":        `{"code":"TENANT_NOT_FOUND","error":"no tenant has this id"}`,
		"tenant_id=2&tenant_id=1": `{"code":"TENANT_NOT_FOUND","error":"no tenant has this id"}`,
		"tenant_id=99999999999":   `{"code":"TENANT_NOT_FOUND","error":"no tenant has this id"}`,
	}
	for query, want := range missing {
		rec := tenantRequest(rig.router, http.MethodGet, "/api/v1/users?"+query, rig.admin, "")
		if rec.Code != http.StatusNotFound || rec.Body.String() != want+"\n" {
			t.Errorf("GET /users?%s = %d %s, want 404 %s", query, rec.Code, rec.Body, want)
		}
	}

	before := accountRow(t, rig.st, 2, rig.worker.ID)
	all := append([]accountRoute{{http.MethodGet, "/api/v1/users", "", auth.ActionUsersRead}}, accountRoutes...)
	for _, query := range []string{"tenant_id=2", "tenant_id=1", "tenant_id=3", "tenant_id=x"} {
		for _, c := range all {
			want := `{"code":"ACTION_NOT_ALLOWED","error":"this action is not allowed to the caller","params":{"action":"` + c.act.Name() + `"}}`
			rec := tenantRequest(rig.router, c.method, c.path(rig.worker.ID, rig.workerLink, query), rig.bossC, c.body)
			if rec.Code != http.StatusForbidden || rec.Body.String() != want+"\n" {
				t.Errorf("boss %s with %s = %d %s, want 403 %s", c.pattern, query, rec.Code, rec.Body, want)
			}
			member := tenantRequest(rig.router, c.method, c.path(rig.worker.ID, rig.workerLink, query), rig.aliceC, c.body)
			if member.Code != http.StatusForbidden || codeOfBody(member) != ErrorAdministratorRequired {
				t.Errorf("alice %s with %s = %d %s, want 403 ADMINISTRATOR_REQUIRED", c.pattern, query, member.Code, member.Body)
			}
		}
	}
	if after := accountRow(t, rig.st, 2, rig.worker.ID); after != before {
		t.Fatalf("worker after the refused calls = %s, want %s", after, before)
	}
}

// An account change records the tenant of the account it changed: a
// platform administrator's change with ?tenant_id=2 names tenant 2 and the
// administrator, a tenant administrator's names its own tenant.
func TestAccountChangesNameTheTenant(t *testing.T) {
	rig := newUsersTenantRig(t)
	var logs bytes.Buffer
	router := Router(Deps{Store: rig.st, Bus: rig.st.Bus, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	worker := itoa(rig.worker.ID)
	for _, c := range []struct {
		caller *http.Cookie
		path   string
	}{
		{rig.admin, "/api/v1/users/" + worker + "/disable?tenant_id=2"},
		{rig.bossC, "/api/v1/users/" + worker + "/enable"},
		{rig.admin, "/api/v1/users/" + itoa(rig.alice.ID) + "/disable"},
	} {
		if rec := tenantRequest(router, http.MethodPost, c.path, c.caller, ""); rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", c.path, rec.Code, rec.Body)
		}
	}
	type entry struct {
		Action string `json:"action"`
		Actor  uint   `json:"actor_user_id"`
		Target uint   `json:"target_user_id"`
		Tenant uint   `json:"tenant_id"`
	}
	var got []entry
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var e struct {
			Msg string `json:"msg"`
			entry
		}
		if json.Unmarshal([]byte(line), &e) == nil && e.Msg == "account changed" {
			got = append(got, e.entry)
		}
	}
	want := []entry{{"disable", 1, rig.worker.ID, 2}, {"enable", rig.boss.ID, rig.worker.ID, 2}, {"disable", 1, rig.alice.ID, 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("account change logs:\n got %+v\nwant %+v", got, want)
	}
}
