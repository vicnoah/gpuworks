package batch

import (
	"net/http"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/auth"
)

// Every /v1 batch route names a member's action (ADR 0101 decision 2), and
// the action list has no route the handler does not serve.
func TestV1RoutesNameAMembersAction(t *testing.T) {
	for _, route := range V1Routes {
		a, ok := V1RouteActions[route]
		if !ok {
			t.Errorf("%s names no action", route)
			continue
		}
		if a.Level() != auth.LevelMember || a.Scope() != auth.ScopeTenant {
			t.Errorf("%s names %s, a %v %v action", route, a, a.Scope(), a.Level())
		}
		method, _, _ := strings.Cut(route, " ")
		want := auth.ActionBatchesRead
		if method != http.MethodGet {
			want = auth.ActionBatchesSubmit
		}
		if a != want {
			t.Errorf("%s names %s, want %s", route, a, want)
		}
	}
	if len(V1RouteActions) != len(V1Routes) {
		t.Errorf("%d route actions for %d routes", len(V1RouteActions), len(V1Routes))
	}
}

// restrictedKeys are API keys of accounts the action restrictions bind
// differently: k-submit may read and submit, k-read only read, k-none
// nothing of the batch actions, k-admin is the platform administrator (the
// rows do not bind it), and k-tenant is a member of tenant 2, whose rows
// allow only reads.
func restrictedKeys() map[string]auth.Claims {
	r := auth.NewActionRestrictions([]auth.RestrictionRow{
		{TenantID: 1, Allow: []string{"batches.read", "batches.submit", "deployments.read"}},
		{TenantID: 1, UserID: 3, Allow: []string{"batches.read"}},
		{TenantID: 1, UserID: 4, Allow: []string{"deployments.read"}},
		{TenantID: 1, UserID: 1},
		{TenantID: 2, Allow: []string{"batches.read"}},
	})
	return map[string]auth.Claims{
		"k-submit": {UserID: 2, Role: "user", Restrictions: r},
		"k-read":   {UserID: 3, Role: "user", Restrictions: r},
		"k-none":   {UserID: 4, Role: "user", Restrictions: r},
		"k-admin":  {UserID: 1, Role: auth.RoleAdmin, Restrictions: r},
		"k-tenant": {UserID: 9, Role: "user", TenantID: 2, Restrictions: r},
	}
}

// Every /v1 batch route checks its action against the key's account with
// the same answer the console gets (ADR 0101 decision 2): a key whose
// account a row does not allow the action is refused 403
// ACTION_NOT_ALLOWED in OpenAI's error shape, with the action, before the
// handler; reads and writes are told apart; the platform administrator's
// key is never bound; an unknown path is still 404 and a refused key still
// 401, both ahead of the action.
//
//	go test -tags tenantguard -run TestV1RoutesCheckTheKeysAccountAgainstTheRestrictions ./internal/server/batch/
func TestV1RoutesCheckTheKeysAccountAgainstTheRestrictions(t *testing.T) {
	r := newRig(t, Config{}, echo)
	r.start()
	keys := restrictedKeys()
	v := &v1Rig{rig: r, h: r.svc.V1Handler(func(req *http.Request) (Owner, auth.Claims, error) {
		c, ok := keys[strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			return Owner{}, auth.Claims{}, ErrInvalidAPIKey
		}
		return Owner{UserID: c.UserID, APIKeyID: c.UserID * 10}, c, nil
	})}
	refused := func(action string) string {
		return `{"error":{"message":"this API key's account may not take action ` + action + `","type":"permission_error","param":null,"code":"ACTION_NOT_ALLOWED","params":{"action":"` + action + `"}}}` + "\n"
	}
	for _, route := range V1Routes {
		method, pattern, _ := strings.Cut(route, " ")
		path := strings.ReplaceAll(pattern, "{id}", "file-000000000000000000000000")
		action := V1RouteActions[route].Name()
		for key, want := range map[string]bool{
			"k-submit": true,
			"k-read":   method == http.MethodGet,
			"k-none":   false,
			"k-admin":  true,
			"k-tenant": method == http.MethodGet,
		} {
			rec := v.do(key, method, path, "", nil)
			if !want {
				if rec.Code != http.StatusForbidden || rec.Body.String() != refused(action) {
					t.Errorf("%s by %s = %d %s, want 403 %s", route, key, rec.Code, rec.Body, refused(action))
				}
				continue
			}
			if rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized {
				t.Errorf("%s by %s = %d %s, want the handler's answer", route, key, rec.Code, rec.Body)
			}
		}
	}
	if rec := v.do("k-none", http.MethodGet, "/v1/nothing", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown path by a restricted key = %d %s, want 404", rec.Code, rec.Body)
	}
	if rec := v.do("k-unknown", http.MethodPost, "/v1/batches", "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("a refused key = %d %s, want 401", rec.Code, rec.Body)
	}
	// Without restrictions in force every key's account may: the answers
	// are those of the routes.
	free := auth.Claims{UserID: 4, Role: "user"}
	v.h = r.svc.V1Handler(func(*http.Request) (Owner, auth.Claims, error) { return Owner{UserID: 4, APIKeyID: 40}, free, nil })
	if rec := v.do("k-none", http.MethodGet, "/v1/batches", "", nil); rec.Code != http.StatusOK {
		t.Errorf("an unrestricted key's list = %d %s", rec.Code, rec.Body)
	}
}
