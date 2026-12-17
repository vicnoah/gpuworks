package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestCredentialsOfASecondTenant ./internal/server/api/

// A session and a platform token of a tenant-2 account authenticate as that
// account, in tenant 2 (ADR 0094 decision 4): the request acts in tenant 2,
// so the platform-token list is tenant 2's and a platform-scope action is
// refused by the role ceiling (ADR 0101), with the wire the console reads.
// The default tenant's administrator keeps seeing only its own tokens.
func TestCredentialsOfASecondTenantActInThatTenant(t *testing.T) {
	st, signer, router := newSessionRouter(t)
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	carol, _, err := st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	raw, session, err := st.CreateManagementSession(carol, time.Hour, 2*time.Hour)
	if err != nil || session.TenantID != 2 {
		t.Fatalf("carol's session = %+v, %v", session, err)
	}
	cookie := &http.Cookie{Name: managementCookie, Value: raw}
	// The bearer form of the same session: the JWT names the session, not
	// the tenant, which the server reads from the session's row.
	bearer, err := signer.Sign(auth.Claims{UserID: carol.ID, Username: "carol", Role: carol.Role, SessionID: session.TokenHash})
	if err != nil {
		t.Fatal(err)
	}
	full, carolToken, err := st.InTenant(2).CreatePlatformToken(carol.ID, "ci", store.PlatformTokenRead, nil)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie, adminBearer := sessionLogin(t, router, "gpuworks-test-password-2026")
	if rec := sessionRequest(router, http.MethodGet, "/api/v1/auth/me", adminCookie, ""); rec.Code != http.StatusOK {
		t.Fatalf("admin /auth/me = %d %s", rec.Code, rec.Body)
	}
	adminToken, _, err := st.InTenant(store.DefaultTenantID).CreatePlatformToken(1, "admin-ci", store.PlatformTokenRead, nil)
	if err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		cookie *http.Cookie
		bearer string
	}{"session cookie": {cookie, ""}, "session bearer": {nil, bearer}, "platform token": {nil, full}} {
		rec := sessionRequest(router, http.MethodGet, "/api/v1/auth/me", c.cookie, c.bearer)
		var me map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &me); rec.Code != http.StatusOK || err != nil || me["username"] != "carol" || me["id"] != float64(carol.ID) {
			t.Fatalf("%s: /auth/me = %d %s, want carol", name, rec.Code, rec.Body)
		}
		rec = sessionRequest(router, http.MethodGet, "/api/v1/nodes", c.cookie, c.bearer)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"code":"ACTION_NOT_ALLOWED"`) {
			t.Fatalf("%s: GET /nodes from tenant 2 = %d %s, want 403 ACTION_NOT_ALLOWED", name, rec.Code, rec.Body)
		}
	}

	rec := sessionRequest(router, http.MethodGet, "/api/v1/platform-tokens", cookie, "")
	var page struct {
		Items []struct {
			ID   uint   `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != http.StatusOK || err != nil || len(page.Items) != 1 || page.Items[0].ID != carolToken.ID {
		t.Fatalf("carol's GET /platform-tokens = %d %s, want her one token", rec.Code, rec.Body)
	}
	rec = sessionRequest(router, http.MethodGet, "/api/v1/platform-tokens", adminCookie, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != http.StatusOK || err != nil || len(page.Items) != 1 || page.Items[0].Name != "admin-ci" {
		t.Fatalf("admin's GET /platform-tokens = %d %s, want only admin-ci", rec.Code, rec.Body)
	}
	if rec := sessionRequest(router, http.MethodGet, "/api/v1/nodes", nil, adminToken); rec.Code != http.StatusOK {
		t.Fatalf("the default tenant's admin token GET /nodes = %d %s", rec.Code, rec.Body)
	}
	rec = sessionRequest(router, http.MethodDelete, "/api/v1/platform-tokens/"+itoa(carolToken.ID), nil, adminBearer)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("the admin revoking carol's token = %d %s, want 404", rec.Code, rec.Body)
	}
	if rec := sessionRequest(router, http.MethodGet, "/api/v1/auth/me", nil, full); rec.Code != http.StatusOK {
		t.Fatalf("carol's token after the admin's refused revoke = %d", rec.Code)
	}
}

// tenantRequest is a management request with a JSON body, authenticated
// by a session cookie, from an address other than sessionLogin's.
func tenantRequest(router http.Handler, method, path string, cookie *http.Cookie, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.7:4321"
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// The account routes a second tenant's administrator may call act in its
// own tenant: the default tenant's administrator (same username, id 1) is
// not found by the external-identity routes, so it cannot be linked to an
// identity the caller controls or lose its links, and changing one's own
// password changes the tenant-2 account's, never the default tenant's
// account of the same name. Failed checks of the tenant-2 password count
// against that account only, so they never throttle the default
// administrator's sign-in.
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestASecondTenantsAccountReachesOnlyItsOwnTenantsAccounts ./internal/server/api/
func TestASecondTenantsAccountReachesOnlyItsOwnTenantsAccounts(t *testing.T) {
	st, _, router := newSessionRouter(t)
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("second-tenant-password-2026")
	if err != nil {
		t.Fatal(err)
	}
	other := store.User{TenantID: 2, Username: "admin", Role: auth.RoleAdmin, PasswordHash: hash}
	if err := st.DB().Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	raw, _, err := st.CreateManagementSession(&other, time.Hour, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: managementCookie, Value: raw}
	link, err := st.LinkIdentity(1, "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ method, path, body, want string }{
		{http.MethodGet, "/api/v1/users/1/identities", "", `{"code":"USER_NOT_FOUND","error":"no account has this id","params":{"id":1}}`},
		{http.MethodPost, "/api/v1/users/1/identities", `{"source":"acme","subject":"corp:taken-over"}`, `{"code":"USER_NOT_FOUND","error":"no account has this id","params":{"id":1}}`},
		{http.MethodDelete, "/api/v1/users/1/identities/" + itoa(link.ID), "", `{"code":"EXTERNAL_IDENTITY_NOT_FOUND","error":"no external identity of this account has this id","params":{"id":` + itoa(link.ID) + `}}`},
	} {
		rec := tenantRequest(router, c.method, c.path, cookie, c.body)
		if rec.Code != http.StatusNotFound || rec.Body.String() != c.want+"\n" {
			t.Fatalf("tenant 2's admin %s %s = %d %s, want 404 %s", c.method, c.path, rec.Code, rec.Body, c.want)
		}
	}
	if links, err := st.ExternalIdentities(1); err != nil || len(links) != 1 || links[0].Subject != "corp:1" {
		t.Fatalf("the default administrator's links after tenant 2's calls = %+v, %v", links, err)
	}
	own := tenantRequest(router, http.MethodPost, "/api/v1/users/"+itoa(other.ID)+"/identities", cookie, `{"source":"acme","subject":"corp:2"}`)
	if own.Code != http.StatusCreated || !strings.Contains(own.Body.String(), `"subject":"corp:2"`) {
		t.Fatalf("tenant 2's admin linking its own account = %d %s", own.Code, own.Body)
	}

	rec := tenantRequest(router, http.MethodPost, "/api/v1/auth/password", cookie,
		`{"current_password":"second-tenant-password-2026","new_password":"changed-password-2026"}`)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"status":"password_changed"}`+"\n" {
		t.Fatalf("tenant 2's admin changing its password = %d %s", rec.Code, rec.Body)
	}
	if _, err := st.InTenant(2).AuthenticateUser("admin", "changed-password-2026"); err != nil {
		t.Fatalf("the tenant-2 account's new password: %v", err)
	}
	if _, err := st.AuthenticateUser("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatalf("the default administrator's password changed: %v", err)
	}

	// Failed checks from another address, past the allowance, hold back
	// only the tenant-2 account.
	// A session is made for the account as it is now, new password hash
	// and all.
	changed, err := st.InTenant(2).UserByID(other.ID)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _, err := st.CreateManagementSession(changed, time.Hour, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	throttled := false
	for range loginFailureAllowance + 2 {
		rec := tenantRequest(router, http.MethodPost, "/api/v1/auth/password", &http.Cookie{Name: managementCookie, Value: fresh},
			`{"current_password":"wrong-password-2026","new_password":"another-password-2026"}`)
		switch rec.Code {
		case http.StatusTooManyRequests:
			throttled = true
		case http.StatusBadRequest:
		default:
			t.Fatalf("a wrong current password = %d %s", rec.Code, rec.Body)
		}
	}
	if !throttled {
		t.Fatal("the tenant-2 account's failed checks were never throttled")
	}
	sessionLogin(t, router, "gpuworks-test-password-2026")
}
