package api

import (
	"net/http"
	"testing"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestAccountListPages' ./internal/server/api/

// With page or page_size, GET /api/v1/users answers one page of the
// tenant's accounts in id order with the tenant's total, from a tenant
// administrator in its own tenant and from a platform administrator with
// ?tenant_id=. A page past the end is empty. A malformed page, a page size
// over the maximum, q and state are refused rather than ignored; a member
// is refused for its level and an anonymous caller is not authenticated.
func TestAccountListPages(t *testing.T) {
	rig := newUsersTenantRig(t)
	pinTimes(t, rig.st, rig.worker.ID)
	want := `{"items":[` + workerJSON(rig.worker.ID, "user") + `],"page":2,"page_size":1,"total":2}`
	for name, c := range map[string]struct {
		caller *http.Cookie
		path   string
	}{
		"tenant 2's administrator":   {rig.bossC, "/api/v1/users?page=2&page_size=1"},
		"the platform administrator": {rig.admin, "/api/v1/users?tenant_id=2&page=2&page_size=1"},
	} {
		rec := tenantRequest(rig.router, http.MethodGet, c.path, c.caller, "")
		if rec.Code != http.StatusOK || rec.Body.String() != want+"\n" {
			t.Errorf("%s: %d\n got %s\nwant %s", name, rec.Code, rec.Body, want)
		}
	}
	if rec := tenantRequest(rig.router, http.MethodGet, "/api/v1/users?page=3&page_size=1", rig.bossC, ""); rec.Code != http.StatusOK ||
		rec.Body.String() != `{"items":[],"page":3,"page_size":1,"total":2}`+"\n" {
		t.Fatalf("a page past the end = %d %s", rec.Code, rec.Body)
	}
	if rec := tenantRequest(rig.router, http.MethodGet, "/api/v1/users?page_size=1", rig.admin, ""); rec.Code != http.StatusOK ||
		len(listedUsernames(t, rec)) != 1 || listedUsernames(t, rec)[0] != "admin" {
		t.Fatalf("the default tenant's first page = %d %s", rec.Code, rec.Body)
	}

	for name, c := range map[string]struct {
		caller *http.Cookie
		path   string
		status int
		want   string
	}{
		"a page that is no number": {rig.bossC, "/api/v1/users?page=x", http.StatusBadRequest,
			`{"code":"LIST_PAGE_INVALID","error":"page must be a whole number (page from 1, page_size from 1 to 200), got \"x\"","params":{"max_page_size":200,"name":"page","value":"x"}}`},
		"a page size over the maximum": {rig.bossC, "/api/v1/users?page_size=201", http.StatusBadRequest,
			`{"code":"LIST_PAGE_INVALID","error":"page_size must be a whole number (page from 1, page_size from 1 to 200), got \"201\"","params":{"max_page_size":200,"name":"page_size","value":"201"}}`},
		"a search": {rig.bossC, "/api/v1/users?q=work&page=1", http.StatusBadRequest,
			`{"code":"LIST_FILTER_INVALID","error":"unknown q filter \"work\"","params":{"name":"q","value":"work"}}`},
		"an empty search": {rig.bossC, "/api/v1/users?q=", http.StatusBadRequest,
			`{"code":"LIST_FILTER_INVALID","error":"unknown q filter \"\"","params":{"name":"q","value":""}}`},
		"a state": {rig.bossC, "/api/v1/users?state=enabled", http.StatusBadRequest,
			`{"code":"LIST_FILTER_INVALID","error":"unknown state filter \"enabled\"","params":{"name":"state","value":"enabled"}}`},
		"a member": {rig.aliceC, "/api/v1/users?page=1", http.StatusForbidden,
			`{"code":"ADMINISTRATOR_REQUIRED","error":"administrator role required"}`},
	} {
		rec := tenantRequest(rig.router, http.MethodGet, c.path, c.caller, "")
		if rec.Code != c.status || rec.Body.String() != c.want+"\n" {
			t.Errorf("%s: %d %s, want %d %s", name, rec.Code, rec.Body, c.status, c.want)
		}
	}
	if rec := sessionRequest(rig.router, http.MethodGet, "/api/v1/users?page=1", nil, ""); rec.Code != http.StatusUnauthorized || codeOfBody(rec) != ErrorAuthenticationRequired {
		t.Fatalf("anonymous page = %d %s", rec.Code, rec.Body)
	}
}
