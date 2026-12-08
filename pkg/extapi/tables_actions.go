package extapi

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// KindActionRestrictions is the action restrictions table (ADR 0101
// decision 5): which actions an account, or every account of a tenant, may
// take, per namespace. Only a compiled module pushes it, in process: no
// manifest may ask for push:actions.restrictions and no plugin is offered
// table.actions.restrictions, so its rows are not part of the frozen gwx/1
// corpus yet (ModuleTableKinds).
const KindActionRestrictions = "actions.restrictions"

// Bounds of an action restrictions table (ErrorStateTooLarge).
const (
	MaxActionRestrictionRows = 10000
	MaxActionsPerRestriction = 256
)

// An action: "<resource>.<verb>" for a core action, "<extension>.<verb>"
// for an extension's, both lower_snake words.
var actionPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}\.[a-z][a-z0-9_]{0,31}$`)

// ActionRestrictionsV1 is table.actions.restrictions@1: what one owner
// restricts. A row names an account by the core's ids, never by a name
// (ADR 0071 decision 8), and allows a set of actions of one namespace.
// Rows are sorted by tenant_id, then user_id, then extension, one per key;
// rows only ever narrow what the role ceiling allows, so the server takes
// the intersection of every row that applies, of every owner. A row of an
// account that is not in the row's tenant matches nothing; no row is
// refused for it.
type ActionRestrictionsV1 struct {
	Rows []ActionRestriction `json:"rows,omitempty"`
}

// ActionRestriction is one row: the actions of one namespace allowed to
// one account (UserID), or to every account of the tenant (UserID 0).
type ActionRestriction struct {
	// TenantID is the tenant's id, at least 1 (the default tenant).
	TenantID uint64 `json:"tenant_id"`
	// UserID is the account's id; 0 names every account of the tenant.
	UserID uint64 `json:"user_id,omitempty"`
	// Extension is the namespace: "" for the core's actions, otherwise
	// the extension (a compiled module's or a package's routes) whose
	// declared actions Allow lists.
	Extension string `json:"extension,omitempty"`
	// Allow is the set of actions of the namespace the row allows, sorted;
	// empty allows none of them. An action the namespace has and Allow
	// does not list is refused, so one the namespace adds later stays
	// refused to a restricted account until the owner lists it.
	Allow []string `json:"allow,omitempty"`
}

func (*ActionRestrictionsV1) TableKind() string { return KindActionRestrictions }
func (*ActionRestrictionsV1) TableSchema() int  { return 1 }

// RestrictionKey is the entry a row is kept, merged and overridden under:
// "<tenant_id>/<user_id>/<extension>", for example "1/0/" for every
// account of the default tenant in the core's namespace.
func RestrictionKey(tenantID, userID uint64, extension string) string {
	return strconv.FormatUint(tenantID, 10) + "/" + strconv.FormatUint(userID, 10) + "/" + extension
}

// Key is the row's RestrictionKey.
func (r *ActionRestriction) Key() string { return RestrictionKey(r.TenantID, r.UserID, r.Extension) }

// Validate checks the body's rules: well-formed tenant, account and
// namespace references, rows in key order with one per key, and allow sets that are
// sorted sets of well-formed actions, each of the row's extension when it
// names one. Whether an action is one the namespace has is the server's
// check: the core's vocabulary and the extensions' declared actions are
// not this package's.
func (t *ActionRestrictionsV1) Validate() error {
	if len(t.Rows) > MaxActionRestrictionRows {
		return tooLarge(KindActionRestrictions, "rows", MaxActionRestrictionRows)
	}
	for i := range t.Rows {
		r := &t.Rows[i]
		at := joinPath("rows", strconv.Itoa(i))
		if len(r.Allow) > MaxActionsPerRestriction {
			return tooLarge(KindActionRestrictions, joinPath(at, "allow"), MaxActionsPerRestriction)
		}
		f := first(
			inRange(joinPath(at, "tenant_id"), int64(min(r.TenantID, maxSafeInteger+1)), 1, maxSafeInteger),
			inRange(joinPath(at, "user_id"), int64(min(r.UserID, maxSafeInteger+1)), 0, maxSafeInteger),
			optionalMatches(joinPath(at, "extension"), r.Extension, packageIDPattern),
			checkSortedSet(joinPath(at, "allow"), r.Allow, actionPattern),
		)
		if f == nil && r.Extension != "" {
			if j := slices.IndexFunc(r.Allow, func(a string) bool { return !strings.HasPrefix(a, r.Extension+".") }); j >= 0 {
				f = &fieldError{field: joinPath(joinPath(at, "allow"), strconv.Itoa(j)), rule: RuleRelation}
			}
		}
		if f == nil && i > 0 {
			switch c := compareRestrictionKeys(&t.Rows[i-1], r); {
			case c == 0:
				f = &fieldError{field: at, rule: RuleDuplicate}
			case c > 0:
				f = &fieldError{field: at, rule: RuleOrder}
			}
		}
		if f != nil {
			f.row = r.Key()
			return stateRejected(KindActionRestrictions, f)
		}
	}
	return nil
}

// compareRestrictionKeys orders rows by tenant_id, then user_id, then
// extension.
func compareRestrictionKeys(a, b *ActionRestriction) int {
	switch {
	case a.TenantID != b.TenantID:
		return cmp.Compare(a.TenantID, b.TenantID)
	case a.UserID != b.UserID:
		return cmp.Compare(a.UserID, b.UserID)
	}
	return strings.Compare(a.Extension, b.Extension)
}

// CompareRestrictions orders rows as a table lists them: by tenant_id, then
// user_id, then extension.
func CompareRestrictions(a, b ActionRestriction) int { return compareRestrictionKeys(&a, &b) }
