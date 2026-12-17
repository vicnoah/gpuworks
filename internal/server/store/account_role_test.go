package store

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestGrantAndRevokeAdmin|TestTheDefaultTenantsRolesAreFixed' ./internal/server/store/

// roleRig is a store with tenant 2 and a member of it, worker, holding a
// platform token and an API key.
type roleRig struct {
	st            *Store
	worker        User
	token, apiKey string
}

func newRoleRig(t *testing.T) roleRig {
	t.Helper()
	st := newTestStore(t)
	if _, _, _, err := st.EnsureAdmin("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	rig := roleRig{st: st, worker: User{TenantID: 2, Username: "worker", Role: memberRole}}
	if err := st.DB().Create(&rig.worker).Error; err != nil {
		t.Fatal(err)
	}
	var err error
	if rig.token, _, err = st.InTenant(2).CreatePlatformToken(rig.worker.ID, "ci", PlatformTokenRead, nil); err != nil {
		t.Fatal(err)
	}
	if rig.apiKey, err = st.InTenant(2).CreateAPIKey("worker-key", rig.worker.ID); err != nil {
		t.Fatal(err)
	}
	return rig
}

// roles answers the role the platform token and the API key carry now, in
// this process, after reading both once so both caches hold them.
func (r roleRig) roles(t *testing.T) (token, key string) {
	t.Helper()
	_, u, err := r.st.VerifyPlatformToken(r.token)
	if err != nil {
		t.Fatal(err)
	}
	id, err := r.st.ResolveAPIKey(r.apiKey)
	if err != nil {
		t.Fatal(err)
	}
	return u.Role, id.Role
}

// In another tenant, GrantAdmin makes a member an administrator and
// RevokeAdmin a member again: the row's role and updated_at are written,
// the account's cached token and key identities follow at once, and one
// management-session event names the account. Asking for the role it
// already has writes and announces nothing. A disabled account changes role
// like any other, and the views offer the change that is open.
func TestGrantAndRevokeAdminInAnotherTenant(t *testing.T) {
	rig := newRoleRig(t)
	tenant := rig.st.InTenant(2)
	if token, key := rig.roles(t); token != memberRole || key != memberRole {
		t.Fatalf("before the grant: token %q, key %q", token, key)
	}
	views, err := tenant.AccountViews([]User{rig.worker})
	if err != nil || !views[0].Actions.GrantAdmin || views[0].Actions.RevokeAdmin {
		t.Fatalf("a member's actions = %+v, %v; want grant only", views, err)
	}
	sub := rig.st.Bus.Subscribe(8, "management-session")
	defer sub.Close()

	// A past updated_at, so the grant's write shows without waiting on the
	// clock.
	before := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	if err := rig.st.DB().Model(&User{}).Where("id = ?", rig.worker.ID).Update("updated_at", before).Error; err != nil {
		t.Fatal(err)
	}
	granted, err := tenant.GrantAdmin(rig.worker.ID)
	if err != nil || granted.Role != auth.RoleAdmin || !granted.UpdatedAt.After(before) {
		t.Fatalf("grant = %+v, %v", granted, err)
	}
	if ev := <-sub.C(); ev.Key != strconv.FormatUint(uint64(rig.worker.ID), 10) || ev.Reason != "role-changed" {
		t.Fatalf("event = %+v", ev)
	}
	if token, key := rig.roles(t); token != auth.RoleAdmin || key != auth.RoleAdmin {
		t.Fatalf("after the grant: token %q, key %q", token, key)
	}
	row, err := tenant.UserByID(rig.worker.ID)
	if err != nil || row.Role != auth.RoleAdmin || !row.UpdatedAt.Equal(granted.UpdatedAt) {
		t.Fatalf("stored after the grant = %+v, %v", row, err)
	}
	views, err = tenant.AccountViews([]User{*row})
	if err != nil || views[0].Actions.GrantAdmin || !views[0].Actions.RevokeAdmin {
		t.Fatalf("an administrator's actions = %+v, %v; want revoke only", views, err)
	}

	again, err := tenant.GrantAdmin(rig.worker.ID)
	if err != nil || again.Role != auth.RoleAdmin || !again.UpdatedAt.Equal(granted.UpdatedAt) {
		t.Fatalf("a second grant = %+v, %v; want the account as it is", again, err)
	}

	if _, err := tenant.DisableUser(rig.worker.ID); err != nil {
		t.Fatal(err)
	}
	revoked, err := tenant.RevokeAdmin(rig.worker.ID)
	if err != nil || revoked.Role != memberRole || revoked.DisabledAt == nil {
		t.Fatalf("revoking a disabled administrator = %+v, %v", revoked, err)
	}
	if ev := <-sub.C(); ev.Key != strconv.FormatUint(uint64(rig.worker.ID), 10) || ev.Reason != "role-changed" {
		t.Fatalf("event after the revoke = %+v", ev)
	}
	if _, err := tenant.EnableUser(rig.worker.ID); err != nil {
		t.Fatal(err)
	}
	if token, key := rig.roles(t); token != memberRole || key != memberRole {
		t.Fatalf("after the revoke: token %q, key %q", token, key)
	}
	if again, err := tenant.RevokeAdmin(rig.worker.ID); err != nil || again.Role != memberRole {
		t.Fatalf("a second revoke = %+v, %v", again, err)
	}
	select {
	case ev := <-sub.C():
		if ev.Reason == "role-changed" {
			t.Fatalf("an unchanged role was announced: %+v", ev)
		}
	default:
	}

	for name, err := range map[string]error{
		"a missing account": func() error { _, err := tenant.GrantAdmin(999999); return err }(),
		"another tenant's":  func() error { _, err := tenant.RevokeAdmin(1); return err }(),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s = %v, want ErrNotFound", name, err)
		}
	}
	if admin, err := rig.st.UserByID(1); err != nil || admin.Role != auth.RoleAdmin {
		t.Fatalf("the default administrator after tenant 2's revoke = %+v, %v", admin, err)
	}
}

// In the default tenant neither change is made, to an administrator (the
// local administrator included) or a member, and the views offer neither;
// a missing account is still not found.
func TestTheDefaultTenantsRolesAreFixed(t *testing.T) {
	rig := newRoleRig(t)
	tenant := rig.st.InTenant(DefaultTenantID)
	member := User{TenantID: DefaultTenantID, Username: "member", Role: memberRole}
	if err := rig.st.DB().Create(&member).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint{1, member.ID} {
		before, err := tenant.UserByID(id)
		if err != nil {
			t.Fatal(err)
		}
		for name, change := range map[string]func(uint) (*User, error){"grant": tenant.GrantAdmin, "revoke": tenant.RevokeAdmin} {
			if _, err := change(id); !errors.Is(err, ErrPlatformAdminRoleFixed) {
				t.Errorf("%s on %s = %v, want ErrPlatformAdminRoleFixed", name, before.Username, err)
			}
		}
		after, err := tenant.UserByID(id)
		if err != nil || after.Role != before.Role || !after.UpdatedAt.Equal(before.UpdatedAt) || after.LocalAdmin != before.LocalAdmin {
			t.Fatalf("%s after refused changes = %+v, want %+v", before.Username, after, before)
		}
		views, err := tenant.AccountViews([]User{*after})
		if err != nil || views[0].Actions.GrantAdmin || views[0].Actions.RevokeAdmin {
			t.Fatalf("%s's actions = %+v, %v; want neither", before.Username, views, err)
		}
	}
	if _, err := tenant.GrantAdmin(999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing default-tenant account = %v, want ErrNotFound", err)
	}
}
