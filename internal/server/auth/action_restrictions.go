package auth

import "slices"

// ActionRestrictions are the action restrictions in force (ADR 0101
// decisions 5 and 6): what the extensions' rows still allow, per tenant
// and per account, in each namespace (the core's actions, or one
// extension's). Pushed state combines every owner's rows into one value
// and publishes it whole; it is never changed after, so a hook reads it
// with no lock. A nil *ActionRestrictions restricts nothing.
//
// Rows only narrow: for a namespace, an account may take an action when its
// tenant's row (user 0) and its own row each allow it, or have no row
// there. Whether the caller is bound by the rows at all is Claims.Decide's.
type ActionRestrictions struct {
	tenants  map[uint]*restrictedSets
	accounts map[restrictedAccount]*restrictedSets
}

type restrictedAccount struct{ tenant, user uint }

// restrictedSets are one key's allowed sets: the core's as a bit set by the
// action's ordinal (nil when the key has no core row), an extension's as a
// set of action names (absent when it has no row of that extension).
type restrictedSets struct {
	core       *actionBits
	extensions map[string]map[string]struct{}
}

// actionBits is a set of core actions by ordinal; an Action is a uint8.
type actionBits [4]uint64

func (b *actionBits) add(a Action)      { b[a>>6] |= 1 << (a & 63) }
func (b *actionBits) has(a Action) bool { return b[a>>6]&(1<<(a&63)) != 0 }

// RestrictionRow is one row of the combined restrictions: the actions of
// Extension ("" for the core's) that UserID of TenantID may take, UserID 0
// standing for every account of the tenant.
type RestrictionRow struct {
	TenantID  uint
	UserID    uint
	Extension string
	Allow     []string
}

// NewActionRestrictions compiles rows into the value the hooks read; nil
// for no rows. Two rows of one key intersect. A core name this build does
// not know allows nothing: a name only ever names an action, so it is one a
// newer build added, and leaving it out only narrows.
func NewActionRestrictions(rows []RestrictionRow) *ActionRestrictions {
	if len(rows) == 0 {
		return nil
	}
	r := &ActionRestrictions{tenants: map[uint]*restrictedSets{}, accounts: map[restrictedAccount]*restrictedSets{}}
	for _, row := range rows {
		var s *restrictedSets
		if row.UserID == 0 {
			if s = r.tenants[row.TenantID]; s == nil {
				s = &restrictedSets{}
				r.tenants[row.TenantID] = s
			}
		} else {
			k := restrictedAccount{row.TenantID, row.UserID}
			if s = r.accounts[k]; s == nil {
				s = &restrictedSets{}
				r.accounts[k] = s
			}
		}
		s.restrict(row.Extension, row.Allow)
	}
	return r
}

// restrict narrows s's set of extension ("" for the core) to allow.
func (s *restrictedSets) restrict(extension string, allow []string) {
	if extension == "" {
		var bits actionBits
		for _, name := range allow {
			if a, ok := ParseAction(name); ok {
				bits.add(a)
			}
		}
		if s.core != nil {
			for i := range bits {
				bits[i] &= s.core[i]
			}
		}
		s.core = &bits
		return
	}
	set := make(map[string]struct{}, len(allow))
	prev, had := s.extensions[extension]
	for _, name := range allow {
		if _, in := prev[name]; had && !in {
			continue
		}
		set[name] = struct{}{}
	}
	if s.extensions == nil {
		s.extensions = map[string]map[string]struct{}{}
	}
	s.extensions[extension] = set
}

func (s *restrictedSets) allows(a Action) bool { return s == nil || s.core == nil || s.core.has(a) }

func (s *restrictedSets) allowsExtension(extension, action string) bool {
	if s == nil {
		return true
	}
	set, ok := s.extensions[extension]
	if !ok {
		return true
	}
	_, in := set[action]
	return in
}

// Allows reports whether the restrictions leave core action a to account
// user of tenant; user 0 (a caller without an account) is bound by the
// tenant's rows alone. Two map lookups, no allocation.
func (r *ActionRestrictions) Allows(tenant, user uint, a Action) bool {
	if r == nil {
		return true
	}
	if !r.tenants[tenant].allows(a) {
		return false
	}
	return user == 0 || r.accounts[restrictedAccount{tenant, user}].allows(a)
}

// AllowsExtension is Allows for action of extension's namespace.
func (r *ActionRestrictions) AllowsExtension(tenant, user uint, extension, action string) bool {
	if r == nil {
		return true
	}
	if !r.tenants[tenant].allowsExtension(extension, action) {
		return false
	}
	return user == 0 || r.accounts[restrictedAccount{tenant, user}].allowsExtension(extension, action)
}

// Decide is the one answer to "may this caller take action a" (ADR 0101
// decisions 4 to 6): the role ceiling (Ceiling), then the action
// restrictions the server filled in when it authenticated the caller. A
// platform administrator and the local administrator are never restricted
// (ADR 0101 decision 5, ADR 0071 decision 11): either could uninstall or
// override what restricts them. A refusal by a restriction is
// CeilingActionNotAllowed; a missing level is still answered first, as
// CeilingAdministratorRequired.
func (c Claims) Decide(a Action) Ceiling {
	ceiling := c.Ceiling(a)
	if ceiling != CeilingAllows || !c.bound() {
		return ceiling
	}
	if !c.Restrictions.Allows(c.tenant(), c.UserID, a) {
		return CeilingActionNotAllowed
	}
	return CeilingAllows
}

// MayExtension reports whether the restrictions leave action of
// extension's namespace to the caller. The route's access level stands for
// the role ceiling of an extension's action and is checked where the route
// is (ADR 0101 decision 7).
func (c Claims) MayExtension(extension, action string) bool {
	return !c.bound() || c.Restrictions.AllowsExtension(c.tenant(), c.UserID, extension, action)
}

// bound reports whether the action restrictions bind the caller.
func (c Claims) bound() bool {
	return c.Restrictions != nil && !c.LocalAdmin && !c.PlatformAdministrator()
}

// tenant is the caller's tenant, the default one for claims without one.
func (c Claims) tenant() uint {
	if c.TenantID == 0 {
		return DefaultTenantID
	}
	return c.TenantID
}

// Actions are the core actions the caller may take now (Decide), in
// ordinal order, by name: the console's effective action set (ADR 0101
// decision 11).
func (c Claims) Actions() []string {
	out := make([]string, 0, len(actionVocabulary))
	for _, a := range AllActions() {
		if c.Decide(a) == CeilingAllows {
			out = append(out, a.Name())
		}
	}
	return slices.Clip(out)
}
