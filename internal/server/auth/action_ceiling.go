package auth

// RoleAdmin is the stored role (users.role) of an administrator; every
// other role is a member's.
const RoleAdmin = "admin"

// DefaultTenantID is the id of the tenant every installation has from the
// start (store.DefaultTenantID is this value, ADR 0094).
const DefaultTenantID = 1

// Ceiling is the role ceiling's answer for an action (ADR 0101 decision 3).
type Ceiling uint8

const (
	// CeilingAllows: the action is within the caller's ceiling.
	CeilingAllows Ceiling = iota + 1
	// CeilingAdministratorRequired: only the level is missing (the action
	// is an administrator's and the caller is not one). The refusal is
	// today's ADMINISTRATOR_REQUIRED.
	CeilingAdministratorRequired
	// CeilingActionNotAllowed: the action's scope is outside the caller's
	// tenant, which no role in it would change. The refusal is
	// ACTION_NOT_ALLOWED.
	CeilingActionNotAllowed
)

// RoleCeiling is the core's role ceiling, the one function that decides
// what a role may do (ADR 0101 decision 3), from the stored role, whether
// the caller's account is in the default tenant, and the action's scope and
// level:
//
//   - in the default tenant, an administrator (the platform administrator)
//     may do every action and a member every member's action, platform
//     ones included: today's rights;
//   - in any other tenant, an administrator may do the actions of tenant
//     or catalog scope, and a member those of them that are a member's.
//
// An unknown scope or level is never allowed.
func RoleCeiling(role string, defaultTenant bool, scope ActionScope, level ActionLevel) Ceiling {
	switch {
	case scope < ScopeTenant || scope > ScopePlatform || level < LevelMember || level > LevelAdmin:
		return CeilingActionNotAllowed
	case scope == ScopePlatform && !defaultTenant:
		return CeilingActionNotAllowed
	case level == LevelAdmin && role != RoleAdmin:
		return CeilingAdministratorRequired
	}
	return CeilingAllows
}

// PlatformAdministrator reports whether role, in the default tenant or not,
// is a platform administrator: one whose ceiling is every action, which is
// what "administrator" means in the contracts written before tenants (ADR
// 0101 decision 3).
func PlatformAdministrator(role string, defaultTenant bool) bool {
	return RoleCeiling(role, defaultTenant, ScopePlatform, LevelAdmin) == CeilingAllows
}

// InDefaultTenant reports whether the caller's account is in the default
// tenant. Claims without a tenant are read as the default tenant's, as a
// credential without one is (ADR 0094).
func (c Claims) InDefaultTenant() bool {
	return c.TenantID == 0 || c.TenantID == DefaultTenantID
}

// Ceiling is the role ceiling's answer for the caller and action a. A
// caller outside the default tenant is also held to the tenant action
// allowlist (OpenToTenants): an action not on it is CeilingActionNotAllowed,
// before its level is asked, as a platform action is.
func (c Claims) Ceiling(a Action) Ceiling {
	defaultTenant := c.InDefaultTenant()
	if !defaultTenant && !OpenToTenants(a) {
		return CeilingActionNotAllowed
	}
	return RoleCeiling(c.Role, defaultTenant, a.Scope(), a.Level())
}

// May reports whether the caller may take action a: within its role
// ceiling and not refused by the action restrictions (Decide).
func (c Claims) May(a Action) bool { return c.Decide(a) == CeilingAllows }

// PlatformAdministrator reports whether the caller is a platform
// administrator.
func (c Claims) PlatformAdministrator() bool {
	return PlatformAdministrator(c.Role, c.InDefaultTenant())
}
