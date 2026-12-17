package store

import (
	"errors"
	"strings"
	"testing"
)

// An administrator sets any account's display name: trimmed, cleared with an
// empty value, refused outside the rule with nothing written, and an account
// of another tenant reads as missing (ADR 0135 decisions 2, 3 and 7).
//
//	go test -tags tenantguard ./internal/server/store -run TestAnAdministratorSetsADisplayName
func TestAnAdministratorSetsADisplayName(t *testing.T) {
	st := openUserIdentitiesStore(t)
	first := st.InTenant(DefaultTenantID)
	carol, _, err := st.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	if carol.DisplayName != "" {
		t.Fatalf("a new account's display name = %q, want none", carol.DisplayName)
	}

	u, err := first.SetUserDisplayName(carol.ID, "  Carol Zhang \t")
	if err != nil || u.DisplayName != "Carol Zhang" {
		t.Fatalf("set = %+v, %v; want Carol Zhang", u, err)
	}
	if got, err := first.UserByID(carol.ID); err != nil || got.DisplayName != "Carol Zhang" || !got.UpdatedAt.Equal(u.UpdatedAt) {
		t.Fatalf("stored = %+v, %v", got, err)
	}
	// A linked account and an administrator are the administrator's to name.
	admin, err := first.UserByID(1)
	if err != nil {
		t.Fatal(err)
	}
	if u, err := first.SetUserDisplayName(admin.ID, "Site Admin"); err != nil || u.DisplayName != "Site Admin" {
		t.Fatalf("naming the administrator = %+v, %v", u, err)
	}

	for name, bad := range map[string]string{
		"too long":       strings.Repeat("名", MaxDisplayName+1),
		"control inside": "Carol\nAdmin",
		"invalid UTF-8":  "Car\xffol",
	} {
		if _, err := first.SetUserDisplayName(carol.ID, bad); !errors.Is(err, ErrDisplayNameInvalid) {
			t.Fatalf("%s = %v, want ErrDisplayNameInvalid", name, err)
		}
	}
	if got, _ := first.UserByID(carol.ID); got.DisplayName != "Carol Zhang" {
		t.Fatalf("a refused value changed the display name to %q", got.DisplayName)
	}

	if u, err := first.SetUserDisplayName(carol.ID, "   "); err != nil || u.DisplayName != "" {
		t.Fatalf("clearing = %+v, %v", u, err)
	}

	second := secondTenant(t, st)
	dave, _, err := second.CreateExternalUser("dave", "acme", "corp:10")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.SetUserDisplayName(dave.ID, "Dave"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("naming another tenant's account = %v, want ErrNotFound", err)
	}
	if _, err := first.SetUserDisplayName(9999, "Nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("naming a missing account = %v, want ErrNotFound", err)
	}
	if got, _ := second.UserByID(dave.ID); got.DisplayName != "" {
		t.Fatalf("another tenant's account was named %q", got.DisplayName)
	}
}

// An account names itself only while it is linked to no external identity;
// MaySetOwnDisplayName says the same, and a link made later is seen by the
// write.
//
//	go test -tags tenantguard ./internal/server/store -run TestAnAccountNamesItselfOnlyWhileUnlinked
func TestAnAccountNamesItselfOnlyWhileUnlinked(t *testing.T) {
	st := openUserIdentitiesStore(t)
	first := st.InTenant(DefaultTenantID)
	local := insertUser(t, st, "local", "user", false)
	carol, _, err := st.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}

	if may, err := first.MaySetOwnDisplayName(local.ID); err != nil || !may {
		t.Fatalf("an unlinked account may = %v, %v; want true", may, err)
	}
	if u, err := first.SetOwnDisplayName(local.ID, " Lucy "); err != nil || u.DisplayName != "Lucy" {
		t.Fatalf("own set = %+v, %v", u, err)
	}

	if may, err := first.MaySetOwnDisplayName(carol.ID); err != nil || may {
		t.Fatalf("a linked account may = %v, %v; want false", may, err)
	}
	if _, err := first.SetOwnDisplayName(carol.ID, "Carol"); !errors.Is(err, ErrDisplayNameFromIdentitySource) {
		t.Fatalf("a linked account naming itself = %v, want ErrDisplayNameFromIdentitySource", err)
	}

	if _, err := first.LinkIdentity(local.ID, "acme", "corp:11"); err != nil {
		t.Fatal(err)
	}
	if _, err := first.SetOwnDisplayName(local.ID, "Lucy L"); !errors.Is(err, ErrDisplayNameFromIdentitySource) {
		t.Fatalf("after a link = %v, want ErrDisplayNameFromIdentitySource", err)
	}
	if got, _ := first.UserByID(local.ID); got.DisplayName != "Lucy" {
		t.Fatalf("display name after the refusal = %q, want Lucy", got.DisplayName)
	}
	// The rule is checked first: an invalid value is that, linked or not.
	if _, err := first.SetOwnDisplayName(carol.ID, "C\x00"); !errors.Is(err, ErrDisplayNameInvalid) {
		t.Fatalf("invalid own value = %v, want ErrDisplayNameInvalid", err)
	}
}

// A connector names the accounts of its identities: on creation, and later
// through the link; an administrator is protected from it, and the paged
// read answers the name.
//
//	go test -tags tenantguard ./internal/server/store -run TestAConnectorNamesItsLinkedAccounts
func TestAConnectorNamesItsLinkedAccounts(t *testing.T) {
	st := openUserIdentitiesStore(t)
	first := st.InTenant(DefaultTenantID)
	carol, _, err := first.CreateNamedExternalUser("carol", " Carol Zhang ", "acme", "corp:9")
	if err != nil || carol.DisplayName != "Carol Zhang" {
		t.Fatalf("create = %+v, %v", carol, err)
	}
	if _, _, err := first.CreateNamedExternalUser("dave", "D\x1b", "acme", "corp:10"); !errors.Is(err, ErrDisplayNameInvalid) {
		t.Fatalf("create with an invalid display name = %v, want ErrDisplayNameInvalid", err)
	}
	if _, _, err := first.LinkedAccount("acme", "corp:10"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the refused create left a link: %v", err)
	}
	if users, err := first.ListUsers(); err != nil || len(users) != 2 {
		t.Fatalf("accounts after the refused create = %d, %v; want the administrator and carol", len(users), err)
	}

	if u, err := first.SetLinkedAccountDisplayName("acme", "corp:9", "Carol Z."); err != nil || u.DisplayName != "Carol Z." {
		t.Fatalf("rename through the link = %+v, %v", u, err)
	}
	page, _, err := first.AccountsBySource("acme", 0, 10)
	if err != nil || len(page) != 1 || page[0].DisplayName != "Carol Z." {
		t.Fatalf("page = %+v, %v", page, err)
	}
	if _, err := first.SetLinkedAccountDisplayName("acme", "corp:404", "X"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unlinked subject = %v, want ErrNotFound", err)
	}

	admin, err := first.UserByID(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.LinkIdentity(admin.ID, "acme", "corp:1"); err != nil {
		t.Fatal(err)
	}
	if _, err := first.SetLinkedAccountDisplayName("acme", "corp:1", "Not the admin"); !errors.Is(err, ErrProtectedAccount) {
		t.Fatalf("a connector naming an administrator = %v, want ErrProtectedAccount", err)
	}
	if got, _ := first.UserByID(admin.ID); got.DisplayName != "" {
		t.Fatalf("the administrator's display name became %q", got.DisplayName)
	}
}

// The column holds the limit too, for a write that bypassed the rule.
func TestTheDisplayNameColumnRefusesAnOverlongValue(t *testing.T) {
	st := openUserIdentitiesStore(t)
	err := st.DB().Exec("UPDATE users SET display_name = ? WHERE id = 1", strings.Repeat("名", MaxDisplayName+1)).Error
	if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("an overlong display name = %v, want the CHECK refusal", err)
	}
	if err := st.DB().Exec("UPDATE users SET display_name = ? WHERE id = 1", strings.Repeat("名", MaxDisplayName)).Error; err != nil {
		t.Fatalf("a display name at the limit: %v", err)
	}
}
