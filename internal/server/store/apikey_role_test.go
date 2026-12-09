package store

import (
	"testing"
	"time"
)

// A resolved API key names its owner's role and tenant, for the /v1 batch
// routes' check (ADR 0101 decision 2); a key without an account has no
// role and the default tenant. A role changed later reaches the cached
// identity on its recheck.
//
//	go test -tags tenantguard -run TestResolveAPIKeyNamesTheOwnersRole ./internal/server/store/
func TestResolveAPIKeyNamesTheOwnersRoleAndTenant(t *testing.T) {
	st := openUserIdentitiesStore(t)
	admin := insertUser(t, st, "key-admin", "admin", false)
	member := insertUser(t, st, "key-member", "user", false)
	for _, c := range []struct {
		owner uint
		role  string
	}{{admin.ID, "admin"}, {member.ID, "user"}, {0, ""}} {
		secret, err := st.InTenant(DefaultTenantID).CreateAPIKey("k", c.owner)
		if err != nil {
			t.Fatal(err)
		}
		id, err := st.ResolveAPIKey(secret)
		if err != nil || id.UserID != c.owner || id.Role != c.role || id.TenantID != uint(DefaultTenantID) {
			t.Fatalf("key of %d = %+v, %v; want role %q in the default tenant", c.owner, id, err, c.role)
		}
	}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	st.apiKeys.now = func() time.Time { return now }
	secret, err := st.InTenant(DefaultTenantID).CreateAPIKey("promoted", member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := st.ResolveAPIKey(secret); err != nil || id.Role != "user" {
		t.Fatalf("before = %+v, %v", id, err)
	}
	if err := st.DB().Model(&User{}).Where("id = ?", member.ID).Update("role", "admin").Error; err != nil {
		t.Fatal(err)
	}
	now = now.Add(apiKeyRecheckEvery + time.Second)
	if id, err := st.ResolveAPIKey(secret); err != nil || id.Role != "admin" {
		t.Fatalf("after the recheck = %+v, %v", id, err)
	}
}
