package store

import (
	"errors"
	"testing"
	"time"
)

// secondTenant writes tenant 2: nothing creates tenants yet, so the test does.
func secondTenant(t *testing.T, st *Store) *TenantStore {
	t.Helper()
	if err := st.DB().Create(&Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	return st.InTenant(2)
}

// The same username and the same (source, subject) are two accounts in two
// tenants, and neither tenant's handle sees the other's.
func TestTenantsKeepTheirOwnAccountsAndIdentities(t *testing.T) {
	st := openUserIdentitiesStore(t)
	first := st.InTenant(DefaultTenantID)
	second := secondTenant(t, st)
	if first.Tenant() != DefaultTenantID || second.Tenant() != 2 {
		t.Fatalf("handles answer for %d and %d", first.Tenant(), second.Tenant())
	}

	carol1, link1, err := st.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	if carol1.TenantID != DefaultTenantID || link1.TenantID != DefaultTenantID {
		t.Fatalf("the Store's account is in tenant %d, its link in %d", carol1.TenantID, link1.TenantID)
	}
	carol2, link2, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatalf("carol in the second tenant: %v", err)
	}
	if carol2.TenantID != 2 || link2.TenantID != 2 || carol2.ID == carol1.ID {
		t.Fatalf("second carol = %+v link %+v", carol2, link2)
	}
	if _, _, err := second.CreateExternalUser("carol", "acme", "corp:10"); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("a second carol in one tenant = %v, want ErrUsernameTaken", err)
	}
	if _, _, err := second.CreateExternalUser("dave", "acme", "corp:9"); !errors.Is(err, ErrIdentityTaken) {
		t.Fatalf("a second acme corp:9 in one tenant = %v, want ErrIdentityTaken", err)
	}

	if u, err := first.FindUserByIdentity("acme", "corp:9"); err != nil || u.ID != carol1.ID {
		t.Fatalf("first tenant's acme corp:9 = %+v, %v", u, err)
	}
	if u, err := second.FindUserByIdentity("acme", "corp:9"); err != nil || u.ID != carol2.ID {
		t.Fatalf("second tenant's acme corp:9 = %+v, %v", u, err)
	}
	// An id of another tenant reads as missing, on every path that takes one.
	if _, err := first.UserByID(carol2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("first tenant reading the second's account = %v, want ErrNotFound", err)
	}
	if _, err := first.DisableUser(carol2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("first tenant disabling the second's account = %v, want ErrNotFound", err)
	}
	if _, err := first.EnableUser(carol2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("first tenant enabling the second's account = %v, want ErrNotFound", err)
	}
	if _, err := first.LinkIdentity(carol2.ID, "acme", "corp:11"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("first tenant linking the second's account = %v, want ErrNotFound", err)
	}
	if _, err := first.UnlinkIdentity(carol2.ID, link2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("first tenant unlinking the second's link = %v, want ErrNotFound", err)
	}
	if links, err := first.ExternalIdentities(carol2.ID); err != nil || len(links) != 0 {
		t.Fatalf("first tenant listing the second's links = %v, %v", links, err)
	}

	users1, err := first.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	users2, err := second.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	if len(users1) != 2 || len(users2) != 1 || users2[0].ID != carol2.ID {
		t.Fatalf("first tenant lists %d accounts, second %+v", len(users1), users2)
	}
	page, next, err := second.AccountsBySource("acme", 0, 10)
	if err != nil || next != 0 || len(page) != 1 || page[0].UserID != carol2.ID {
		t.Fatalf("second tenant's acme accounts = %+v next %d err %v", page, next, err)
	}

	// A connector's write in one tenant leaves the other tenant's person alone.
	if _, err := second.DisableLinkedAccount("acme", "corp:9"); err != nil {
		t.Fatal(err)
	}
	if _, err := first.FindUserByIdentity("acme", "corp:9"); err != nil {
		t.Fatalf("disabling in the second tenant reached the first: %v", err)
	}
	if _, err := second.FindUserByIdentity("acme", "corp:9"); !errors.Is(err, ErrUserDisabled) {
		t.Fatalf("second tenant's disabled account = %v, want ErrUserDisabled", err)
	}
	if _, err := second.RenameLinkedAccount("acme", "corp:9", "admin"); err != nil {
		t.Fatalf("renaming to a username only another tenant has: %v", err)
	}
	if _, err := first.AuthenticateUser("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatalf("the first tenant's admin no longer signs in: %v", err)
	}
	if _, err := second.AuthenticateUser("admin", "gpuworks-test-password-2026"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the second tenant's admin (no password) signed in: %v", err)
	}
}

// The floor of enabled local administrators counts the whole installation,
// and every local administrator is an account of the default tenant (ADR 0094
// decision 3), so the floor is counted there: another tenant's enabled
// administrator does not let the installation's only local administrator go.
func TestLocalAdministratorFloorIsTheDefaultTenants(t *testing.T) {
	st := openUserIdentitiesStore(t)
	second := secondTenant(t, st)
	var admin User
	if err := st.DB().Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	other := &User{TenantID: 2, Username: "admin", PasswordHash: admin.PasswordHash, Role: "admin"}
	if err := st.DB().Create(other).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := st.DisableUser(admin.ID); !errors.Is(err, ErrLastLocalAdmin) {
		t.Fatalf("disabling the installation's only local administrator = %v, want ErrLastLocalAdmin", err)
	}
	if _, err := second.DisableUser(other.ID); err != nil {
		t.Fatalf("disabling the second tenant's administrator, not a local one: %v", err)
	}
}

// A credential does not record its tenant until step 2 (API keys) or step 3
// (sessions, platform tokens, sign-in tickets) of ADR 0094, so the account
// behind one is read in the default tenant with the predicate written out
// (decision 4). The default tenant's account authenticates; the second
// tenant's reads as missing, so its session cannot be made and an API key it
// owns finds no owner to be disabled.
func TestCredentialOwnersAreReadInTheDefaultTenant(t *testing.T) {
	st := openUserIdentitiesStore(t)
	second := secondTenant(t, st)
	admin, err := st.AuthenticateUser("admin", "gpuworks-test-password-2026")
	if err != nil {
		t.Fatal(err)
	}
	credential, _, err := st.CreateManagementSession(admin, time.Hour, 2*time.Hour)
	if err != nil {
		t.Fatalf("a session for the default tenant's account: %v", err)
	}
	if got, _, err := st.ManagementSessionByHash(HashToken(credential)); err != nil || got.ID != admin.ID {
		t.Fatalf("the session's account = %+v, %v; want the admin", got, err)
	}

	carol, carolLink, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateManagementSession(carol, time.Hour, 2*time.Hour); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a session for the second tenant's account = %v, want ErrNotFound", err)
	}
	// A session row of the second tenant's account, as another process
	// could have written it: its account is not found, so it is refused.
	now := time.Now().UTC()
	if err := st.DB().Create(&ManagementSession{TokenHash: HashToken("carol-session"), UserID: carol.ID,
		ExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(2 * time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ManagementSessionByHash(HashToken("carol-session")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the session of the second tenant's account = %v, want ErrNotFound", err)
	}
	token, _, err := st.CreatePlatformToken(carol.ID, "ci", PlatformTokenRead, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.VerifyPlatformToken(token); !errors.Is(err, ErrInvalidPlatformToken) {
		t.Fatalf("the platform token of the second tenant's account = %v, want ErrInvalidPlatformToken", err)
	}
	ticket, err := st.IssueSignInTicket(carol.ID, carolLink.ID, "acme", testHandle, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RedeemSignInTicket(ticket, "acme", testHandle); !errors.Is(err, ErrSignInTicketInvalid) {
		t.Fatalf("the sign-in ticket of the second tenant's account = %v, want ErrSignInTicketInvalid", err)
	}
	if links, err := second.ExternalIdentities(carol.ID); err != nil || len(links) != 1 || links[0].LastSignInAt != nil {
		t.Fatalf("the refused ticket touched the second tenant's link: %+v, %v", links, err)
	}
	// An API key stores its tenant, its owner's (ADR 0099 decision 4): a key
	// of the second tenant's account is made in that tenant and resolves
	// there, with its owner read in it (the dynamic check refuses a key of
	// another tenant's account, TestTenantGuardChecksAPIKeyOwnersAndGrants).
	// A disabled owner refuses its key; a key whose
	// owner has no row in the key's tenant, and the user 0 keys, are not
	// refused.
	key, err := second.CreateAPIKey("carol-key", carol.ID)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := st.ResolveAPIKey(key)
	if err != nil || identity.TenantID != 2 || identity.UserID != carol.ID {
		t.Fatalf("the second tenant's key resolved to %+v, %v; want carol in tenant 2", identity, err)
	}
	if _, err := apiKeyOwnerRefused(st.db, 2, carol.ID); err != nil {
		t.Fatalf("the key of the second tenant's enabled account = %v, want accepted", err)
	}
	if _, err := second.DisableUser(carol.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := apiKeyOwnerRefused(st.db, 2, carol.ID); !errors.Is(err, ErrInvalidAPIKey) || !errors.Is(err, ErrUserDisabled) {
		t.Fatalf("the key of the second tenant's disabled account = %v, want ErrInvalidAPIKey and ErrUserDisabled", err)
	}
	for _, owner := range []uint{0, carol.ID + 1000} {
		if _, err := apiKeyOwnerRefused(st.db, 2, owner); err != nil {
			t.Fatalf("the key of owner %d, which has no account = %v, want accepted", owner, err)
		}
	}
	if _, err := st.DisableUser(admin.ID); !errors.Is(err, ErrLastLocalAdmin) {
		t.Fatalf("disabling the only local administrator = %v", err)
	}
}

// Every method of the handle answers in its own tenant, the ones the test
// above does not reach included: run in tenant 2 beside the same person in
// the default tenant, each reads and changes only tenant 2's rows. Under the
// tenantguard tag the dynamic check also compares each statement's tenant
// with the handle's, which it cannot do while every statement carries 1.
func TestEveryHandleMethodStaysInItsTenant(t *testing.T) {
	st := openUserIdentitiesStore(t)
	first := st.InTenant(DefaultTenantID)
	second := secondTenant(t, st)
	carol1, _, err := first.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	carol2, link2, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}

	if u, err := second.UserByID(carol2.ID); err != nil || u.TenantID != 2 {
		t.Fatalf("second.UserByID = %+v, %v", u, err)
	}
	if u, l, err := second.LinkedAccount("acme", "corp:9"); err != nil || u.ID != carol2.ID || l.ID != link2.ID {
		t.Fatalf("second.LinkedAccount = %+v %+v %v", u, l, err)
	}
	extra, err := second.LinkIdentity(carol2.ID, "acme", "corp:10")
	if err != nil || extra.TenantID != 2 {
		t.Fatalf("second.LinkIdentity = %+v, %v", extra, err)
	}
	if _, err := first.LinkIdentity(carol1.ID, "acme", "corp:10"); err != nil {
		t.Fatalf("the same identity in the default tenant: %v", err)
	}
	if links, err := second.ExternalIdentities(carol2.ID); err != nil || len(links) != 2 {
		t.Fatalf("second.ExternalIdentities = %+v, %v", links, err)
	}
	if removed, err := second.UnlinkIdentity(carol2.ID, extra.ID); err != nil || removed.ID != extra.ID {
		t.Fatalf("second.UnlinkIdentity = %+v, %v", removed, err)
	}
	if links, err := first.ExternalIdentities(carol1.ID); err != nil || len(links) != 2 {
		t.Fatalf("unlinking in tenant 2 reached the default tenant's links: %+v, %v", links, err)
	}

	if err := second.setUserPassword("carol", "carol-test-password-2026", false); err != nil {
		t.Fatalf("second.setUserPassword: %v", err)
	}
	if u, err := second.AuthenticateUser("carol", "carol-test-password-2026"); err != nil || u.ID != carol2.ID {
		t.Fatalf("tenant 2's carol with her new password = %+v, %v", u, err)
	}
	if _, err := first.AuthenticateUser("carol", "carol-test-password-2026"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the default tenant's carol took tenant 2's password: %v", err)
	}

	session, _, err := st.CreateManagementSession(carol1, time.Hour, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if u, n, err := second.RevokeLinkedAccountSessions("acme", "corp:9"); err != nil || u.ID != carol2.ID || n != 0 {
		t.Fatalf("second.RevokeLinkedAccountSessions = %+v %d %v", u, n, err)
	}
	if _, _, err := st.ManagementSessionByHash(HashToken(session)); err != nil {
		t.Fatalf("signing tenant 2's carol out ended the default tenant's session: %v", err)
	}

	if _, err := second.DisableUser(carol2.ID); err != nil {
		t.Fatal(err)
	}
	if u, err := second.EnableUser(carol2.ID); err != nil || u.DisabledAt != nil {
		t.Fatalf("second.EnableUser = %+v, %v", u, err)
	}
	if _, err := second.DisableLinkedAccount("acme", "corp:9"); err != nil {
		t.Fatal(err)
	}
	if u, err := second.EnableLinkedAccount("acme", "corp:9"); err != nil || u.ID != carol2.ID {
		t.Fatalf("second.EnableLinkedAccount = %+v, %v", u, err)
	}

	var rows []User
	if err := st.DB().Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, u := range rows {
		want := DefaultTenantID
		if u.ID == carol2.ID {
			want = 2
		}
		if u.TenantID != want || u.DisabledAt != nil {
			t.Fatalf("after tenant 2's writes, account %d %q is in tenant %d (disabled %v); want tenant %d, enabled", u.ID, u.Username, u.TenantID, u.DisabledAt, want)
		}
	}
}
