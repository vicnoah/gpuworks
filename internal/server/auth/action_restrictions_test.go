package auth

import (
	"slices"
	"testing"
)

// The rows a test restricts with: in the default tenant every account may
// read deployments and nodes and update nodes, account 7 only read
// deployments and nodes, and in extension acme_reports only read; in
// tenant 2 account 9 may only read deployments.
func testRestrictions() *ActionRestrictions {
	return NewActionRestrictions([]RestrictionRow{
		{TenantID: DefaultTenantID, Allow: []string{"deployments.read", "nodes.read", "nodes.update"}},
		{TenantID: DefaultTenantID, UserID: 7, Allow: []string{"deployments.read", "nodes.read", "users.read"}},
		{TenantID: DefaultTenantID, UserID: 7, Extension: "acme_reports", Allow: []string{"acme_reports.read"}},
		{TenantID: 2, UserID: 9, Allow: []string{"deployments.read"}},
	})
}

// A key's rows narrow its namespace only: the tenant's row binds every
// account of the tenant, an account's row adds to it (the intersection),
// and an account or tenant without rows, or a namespace without one, keeps
// what the ceiling gives.
func TestRestrictionsIntersectTheTenantAndTheAccount(t *testing.T) {
	r := testRestrictions()
	for _, c := range []struct {
		tenant, user uint
		action       Action
		want         bool
	}{
		{DefaultTenantID, 3, ActionDeploymentsRead, true},
		{DefaultTenantID, 3, ActionNodesUpdate, true},
		{DefaultTenantID, 3, ActionDeploymentsCreate, false},
		{DefaultTenantID, 0, ActionNodesUpdate, true}, // no account: the tenant's row alone
		{DefaultTenantID, 0, ActionDeploymentsCreate, false},
		{DefaultTenantID, 7, ActionNodesRead, true},
		{DefaultTenantID, 7, ActionNodesUpdate, false}, // the tenant allows it, the account does not
		{DefaultTenantID, 7, ActionUsersRead, false},   // the account allows it, the tenant does not
		{2, 9, ActionDeploymentsRead, true},
		{2, 9, ActionDeploymentsCreate, false},
		{2, 10, ActionDeploymentsCreate, true}, // no row of tenant 2 binds account 10
		{3, 7, ActionDeploymentsCreate, true},  // account 7's rows are the default tenant's
	} {
		if got := r.Allows(c.tenant, c.user, c.action); got != c.want {
			t.Errorf("Allows(%d, %d, %s) = %t, want %t", c.tenant, c.user, c.action, got, c.want)
		}
	}
	for _, c := range []struct {
		user              uint
		extension, action string
		want              bool
	}{
		{7, "acme_reports", "acme_reports.read", true},
		{7, "acme_reports", "acme_reports.export", false},
		{7, "acme_backup", "acme_backup.run", true}, // no row of that namespace
		{3, "acme_reports", "acme_reports.export", true},
	} {
		if got := r.AllowsExtension(DefaultTenantID, c.user, c.extension, c.action); got != c.want {
			t.Errorf("AllowsExtension(%d, %s, %s) = %t, want %t", c.user, c.extension, c.action, got, c.want)
		}
	}
	var none *ActionRestrictions
	if !none.Allows(DefaultTenantID, 7, ActionNodesDelete) || !none.AllowsExtension(DefaultTenantID, 7, "acme_reports", "acme_reports.export") {
		t.Fatal("no restrictions refused an action")
	}
	if NewActionRestrictions(nil) != nil {
		t.Fatal("no rows compiled to restrictions")
	}
}

// Two rows of one key intersect, in either order; an empty set allows
// nothing of its namespace, and a core name this build does not know
// allows nothing rather than everything.
func TestRestrictionRowsOfOneKeyIntersect(t *testing.T) {
	a := []string{"deployments.read", "nodes.read"}
	b := []string{"nodes.read", "nodes.update"}
	for _, rows := range [][]RestrictionRow{
		{{TenantID: 1, UserID: 4, Allow: a}, {TenantID: 1, UserID: 4, Allow: b}},
		{{TenantID: 1, UserID: 4, Allow: b}, {TenantID: 1, UserID: 4, Allow: a}},
	} {
		r := NewActionRestrictions(rows)
		if !r.Allows(1, 4, ActionNodesRead) || r.Allows(1, 4, ActionDeploymentsRead) || r.Allows(1, 4, ActionNodesUpdate) {
			t.Fatalf("%v did not intersect", rows)
		}
	}
	ext := NewActionRestrictions([]RestrictionRow{
		{TenantID: 1, Extension: "acme_reports", Allow: []string{"acme_reports.read", "acme_reports.run"}},
		{TenantID: 1, Extension: "acme_reports", Allow: []string{"acme_reports.run"}},
	})
	if ext.AllowsExtension(1, 4, "acme_reports", "acme_reports.read") || !ext.AllowsExtension(1, 4, "acme_reports", "acme_reports.run") {
		t.Fatal("an extension's rows of one key did not intersect")
	}
	empty := NewActionRestrictions([]RestrictionRow{{TenantID: 1}, {TenantID: 1, Extension: "acme_reports"}})
	if empty.Allows(1, 4, ActionDeploymentsRead) || empty.AllowsExtension(1, 4, "acme_reports", "acme_reports.read") {
		t.Fatal("an empty set allowed an action")
	}
	unknown := NewActionRestrictions([]RestrictionRow{{TenantID: 1, Allow: []string{"quotas.read"}}})
	for _, act := range AllActions() {
		if unknown.Allows(1, 4, act) {
			t.Fatalf("a row naming only an unknown action allowed %s", act)
		}
	}
}

// Decide answers the ceiling first and the restrictions after: a member
// lacking the level still hears ADMINISTRATOR_REQUIRED, a restricted
// action is ACTION_NOT_ALLOWED, and platform administrators and the local
// administrator are never bound; a tenant administrator and members are,
// in the default tenant and in another.
func TestDecideAsksTheCeilingThenTheRestrictions(t *testing.T) {
	r := testRestrictions()
	for _, c := range []struct {
		name   string
		claims Claims
		action Action
		want   Ceiling
	}{
		{"member, allowed", Claims{UserID: 3, Role: "user", Restrictions: r}, ActionNodesUpdate, CeilingAllows},
		{"member, restricted", Claims{UserID: 3, Role: "user", Restrictions: r}, ActionDeploymentsCreate, CeilingActionNotAllowed},
		{"member, an administrator's action", Claims{UserID: 3, Role: "user", Restrictions: r}, ActionUsersManage, CeilingAdministratorRequired},
		{"member, by its own row", Claims{UserID: 7, Role: "user", Restrictions: r}, ActionNodesUpdate, CeilingActionNotAllowed},
		{"member, no restrictions", Claims{UserID: 7, Role: "user"}, ActionNodesUpdate, CeilingAllows},
		{"platform administrator", Claims{UserID: 7, Role: RoleAdmin, Restrictions: r}, ActionNodesDelete, CeilingAllows},
		{"platform administrator of tenant 1", Claims{UserID: 7, Role: RoleAdmin, TenantID: DefaultTenantID, Restrictions: r}, ActionUsersManage, CeilingAllows},
		{"local administrator", Claims{UserID: 7, Role: RoleAdmin, LocalAdmin: true, Restrictions: r}, ActionPluginsManage, CeilingAllows},
		{"tenant administrator, restricted", Claims{UserID: 9, Role: RoleAdmin, TenantID: 2, Restrictions: r}, ActionUsersManage, CeilingActionNotAllowed},
		{"tenant administrator, allowed", Claims{UserID: 9, Role: RoleAdmin, TenantID: 2, Restrictions: r}, ActionDeploymentsRead, CeilingAllows},
		{"tenant administrator, a platform action", Claims{UserID: 9, Role: RoleAdmin, TenantID: 2, Restrictions: r}, ActionNodesRead, CeilingActionNotAllowed},
		{"tenant member, unbound account", Claims{UserID: 10, Role: "user", TenantID: 2, Restrictions: r}, ActionDeploymentsCreate, CeilingAllows},
	} {
		if got := c.claims.Decide(c.action); got != c.want {
			t.Errorf("%s: Decide(%s) = %v, want %v", c.name, c.action, got, c.want)
		}
		if got := c.claims.May(c.action); got != (c.want == CeilingAllows) {
			t.Errorf("%s: May(%s) = %t", c.name, c.action, got)
		}
	}
	member := Claims{UserID: 7, Role: "user", Restrictions: r}
	if !member.MayExtension("acme_reports", "acme_reports.read") || member.MayExtension("acme_reports", "acme_reports.export") {
		t.Fatal("the member's extension row was not applied")
	}
	admin := Claims{UserID: 7, Role: RoleAdmin, Restrictions: r}
	if !admin.MayExtension("acme_reports", "acme_reports.export") {
		t.Fatal("a platform administrator was bound by an extension row")
	}
}

// The console's effective action set is every core action Decide allows,
// by name in ordinal order.
func TestActionsAreWhatDecideAllows(t *testing.T) {
	member := Claims{UserID: 7, Role: "user", Restrictions: testRestrictions()}
	if got := member.Actions(); !slices.Equal(got, []string{"deployments.read", "nodes.read"}) {
		t.Fatalf("restricted member's actions = %v", got)
	}
	admin := Claims{UserID: 7, Role: RoleAdmin, Restrictions: testRestrictions()}
	if got := admin.Actions(); len(got) != len(AllActions()) {
		t.Fatalf("platform administrator's actions = %d of %d", len(got), len(AllActions()))
	}
	free := Claims{UserID: 3, Role: "user"}
	for _, name := range free.Actions() {
		a, _ := ParseAction(name)
		if a.Level() != LevelMember {
			t.Fatalf("an unrestricted member's actions list %s", name)
		}
	}
}

// The check on every management request allocates nothing on the allow
// path, with rows in force for the caller's tenant and account (ADR 0101
// decision 6).
//
//	go test -tags tenantguard -run TestDecideAllocatesNothing ./internal/server/auth/
func TestDecideAllocatesNothing(t *testing.T) {
	r := testRestrictions()
	member := Claims{UserID: 7, Role: "user", Restrictions: r}
	tenantAdmin := Claims{UserID: 9, Role: RoleAdmin, TenantID: 2, Restrictions: r}
	admin := Claims{UserID: 1, Role: RoleAdmin, Restrictions: r}
	if n := testing.AllocsPerRun(200, func() {
		if member.Decide(ActionNodesRead) != CeilingAllows || tenantAdmin.Decide(ActionDeploymentsRead) != CeilingAllows ||
			admin.Decide(ActionNodesDelete) != CeilingAllows || !member.MayExtension("acme_reports", "acme_reports.read") {
			panic("refused")
		}
	}); n != 0 {
		t.Fatalf("the allow path allocates %v times", n)
	}
}
