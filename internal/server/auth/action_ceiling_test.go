package auth

import "testing"

// The role ceiling is ADR 0101 decision 3's table, for every action of the
// vocabulary.
func TestRoleCeilingIsTheDecidedTable(t *testing.T) {
	for _, a := range AllActions() {
		platform, admin := a.Scope() == ScopePlatform, a.Level() == LevelAdmin
		for _, tc := range []struct {
			caller        string
			role          string
			defaultTenant bool
			want          Ceiling
		}{
			// The platform administrator: every action.
			{"platform administrator", RoleAdmin, true, CeilingAllows},
			// A member of the default tenant: every member's action,
			// platform ones included.
			{"default member", "user", true, map[bool]Ceiling{false: CeilingAllows, true: CeilingAdministratorRequired}[admin]},
			// A tenant administrator: every tenant or catalog action.
			{"tenant administrator", RoleAdmin, false, map[bool]Ceiling{false: CeilingAllows, true: CeilingActionNotAllowed}[platform]},
			// A member of another tenant: the member's ones of them; a
			// platform action is out of scope whatever its level.
			{"tenant member", "user", false, func() Ceiling {
				switch {
				case platform:
					return CeilingActionNotAllowed
				case admin:
					return CeilingAdministratorRequired
				}
				return CeilingAllows
			}()},
		} {
			if got := RoleCeiling(tc.role, tc.defaultTenant, a.Scope(), a.Level()); got != tc.want {
				t.Errorf("%s, %s (%v %v): %v, want %v", tc.caller, a, a.Scope(), a.Level(), got, tc.want)
			}
		}
	}
}

// A role other than admin is a member's, and an unknown scope or level is
// never allowed, not even to the platform administrator.
func TestRoleCeilingRefusesWhatItDoesNotKnow(t *testing.T) {
	if got := RoleCeiling("auditor", true, ScopeTenant, LevelAdmin); got != CeilingAdministratorRequired {
		t.Errorf("unknown role on an administrator's action: %v", got)
	}
	if got := RoleCeiling("", true, ScopeTenant, LevelMember); got != CeilingAllows {
		t.Errorf("empty role on a member's action: %v", got)
	}
	for _, tc := range []struct {
		scope ActionScope
		level ActionLevel
	}{{0, LevelMember}, {ScopePlatform + 1, LevelMember}, {ScopeTenant, 0}, {ScopeTenant, LevelAdmin + 1}} {
		if got := RoleCeiling(RoleAdmin, true, tc.scope, tc.level); got != CeilingActionNotAllowed {
			t.Errorf("scope %d level %d: %v", tc.scope, tc.level, got)
		}
	}
	if (Claims{Role: RoleAdmin}).May(NoAction) {
		t.Error("the zero action is allowed")
	}
}

// Claims read their tenant as the default one when they carry none, and
// the platform administrator is an administrator of the default tenant.
func TestClaimsAskTheCeilingWithTheirTenant(t *testing.T) {
	for _, tc := range []struct {
		claims        Claims
		defaultTenant bool
		platform      bool
	}{
		{Claims{Role: RoleAdmin}, true, true},
		{Claims{Role: RoleAdmin, TenantID: DefaultTenantID}, true, true},
		{Claims{Role: RoleAdmin, TenantID: 2}, false, false},
		{Claims{Role: "user"}, true, false},
		{Claims{Role: "user", TenantID: 2}, false, false},
	} {
		if got := tc.claims.InDefaultTenant(); got != tc.defaultTenant {
			t.Errorf("%+v: InDefaultTenant = %t", tc.claims, got)
		}
		if got := tc.claims.PlatformAdministrator(); got != tc.platform {
			t.Errorf("%+v: PlatformAdministrator = %t", tc.claims, got)
		}
		if got, want := tc.claims.Ceiling(ActionNodesTerminal), RoleCeiling(tc.claims.Role, tc.defaultTenant, ScopePlatform, LevelAdmin); got != want {
			t.Errorf("%+v: Ceiling(nodes.terminal) = %v, want %v", tc.claims, got, want)
		}
		if tc.claims.May(ActionNodesTerminal) != tc.platform {
			t.Errorf("%+v: May(nodes.terminal) = %t", tc.claims, !tc.platform)
		}
	}
}

func TestRoleCeilingAllocatesNothing(t *testing.T) {
	c := Claims{Role: RoleAdmin, TenantID: DefaultTenantID}
	if n := testing.AllocsPerRun(100, func() { _ = c.May(ActionDeploymentsCreate) }); n != 0 {
		t.Fatalf("May allocates %v times", n)
	}
}
