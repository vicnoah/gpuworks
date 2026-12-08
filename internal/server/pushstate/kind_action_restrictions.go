package pushstate

import (
	"reflect"
	"slices"
	"strconv"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// actionRestrictionsKind is the action restrictions table (ADR 0101
// decision 5): a restriction that narrows, per tenant and per account and
// per namespace, the actions the role ceiling allows. Several owners'
// rows of one key intersect (mergeIntersect), so a push only ever takes
// away. It needs the administrator's approved push:actions.restrictions,
// which today only a compiled module's declaration gives (extapi keeps the
// kind out of the plugin vocabulary). Its rows never lapse: an owner that
// is down, disabled or no longer verifies keeps them in force, and only an
// uninstall, a withdrawal, a clear or an override of a row releases one.
// A table is written whole on every push.
var actionRestrictionsKind = &tableKind{
	name:        extapi.KindActionRestrictions,
	class:       extapi.Restrict,
	access:      accessApproved,
	merge:       mergeIntersect,
	modulesOnly: true,
	owns:        ownsActionRestrictions,
	count:       func(t extapi.Table) int { return len(t.(*extapi.ActionRestrictionsV1).Rows) },
	normalize: func(table extapi.Table) extapi.Table {
		t := table.(*extapi.ActionRestrictionsV1)
		out := &extapi.ActionRestrictionsV1{}
		for _, r := range t.Rows {
			out.Rows = append(out.Rows, extapi.ActionRestriction{TenantID: r.TenantID, UserID: r.UserID, Extension: r.Extension, Allow: normActions(r.Allow)})
		}
		slices.SortFunc(out.Rows, extapi.CompareRestrictions)
		return out
	},
	entries: func(t extapi.Table) map[string]any {
		out := map[string]any{}
		for _, r := range t.(*extapi.ActionRestrictionsV1).Rows {
			out[r.Key()] = r
		}
		return out
	},
	whole: true,
	rows: func(owner string, table extapi.Table, keep func(string) bool, _ paramRows, r *pstate.Rows) {
		for _, row := range table.(*extapi.ActionRestrictionsV1).Rows {
			if !keep(row.Key()) {
				continue
			}
			r.ActionRestrictions = append(r.ActionRestrictions, pstate.ActionRestriction{Owner: owner,
				TenantID: int64(row.TenantID), UserID: int64(row.UserID), Extension: row.Extension, Allow: pstate.ActionSet(slices.Clone(row.Allow))})
		}
	},
	empty: func() extapi.Table { return &extapi.ActionRestrictionsV1{} },
	load: func(r *pstate.Rows, l *loader) {
		for _, a := range r.ActionRestrictions {
			if t, ok := l.table(a.Owner, extapi.KindActionRestrictions).(*extapi.ActionRestrictionsV1); ok {
				t.Rows = append(t.Rows, extapi.ActionRestriction{TenantID: uint64(a.TenantID), UserID: uint64(a.UserID), Extension: a.Extension, Allow: normActions(a.Allow)})
			}
		}
	},
	compile: func(_ string, table extapi.Table) any {
		t := table.(*extapi.ActionRestrictionsV1)
		out := make(map[string]extapi.ActionRestriction, len(t.Rows))
		for _, r := range t.Rows {
			out[r.Key()] = r
		}
		return out
	},
	combine: func(s *State, c *Combined, e *combineEnv) {
		// Rows do not follow the clock: a recombination for a step, a
		// grace or an owner going down reuses them.
		if e.prev != nil && !e.dirty {
			c.actionRows, c.actions = e.prev.actionRows, e.prev.actions
			return
		}
		c.actionRows = s.combineActionRowsLocked(e.overrides)
		c.actions = compileActionRows(c.actionRows)
	},
	// A change of what is allowed changes the console's action set.
	changed: func(_ *State, prev, c *Combined) ([]uint, bool) {
		if prev == nil {
			return nil, len(c.actionRows) > 0
		}
		return nil, !reflect.DeepEqual(prev.actionRows, c.actionRows)
	},
	// The accounts whose rows loosen: those the owner's rows narrowed that
	// no other owner narrows as much, each counted once whatever the
	// namespaces. A tenant's row (user 0) binds every account of the
	// tenant, which pushed state does not read; it is not counted.
	impact: func(_ *State, with, without *Combined, im *Impact) {
		type account struct{ tenant, user uint64 }
		loosened := map[account]bool{}
		for key, r := range with.actionRows {
			if r.UserID == 0 {
				continue
			}
			if other, still := without.actionRows[key]; !still || !slices.Equal(other.Allow, r.Allow) {
				loosened[account{r.TenantID, r.UserID}] = true
			}
		}
		im.UsersAffected += len(loosened)
	},
	override: func(p *part, req OverrideRequest, _ int64) *messages.ProductError {
		if _, ok := restrictionsOf(p)[req.Entry]; !ok {
			return overrideRejected(req, "no_entry", "the extension has no restriction of that tenant, account and namespace")
		}
		if req.Action != OverrideDelete || req.Value != nil {
			return overrideRejected(req, "action", "an action restriction can only be deleted")
		}
		return nil
	},
	entryValue: func(t extapi.Table, entry string) any {
		for _, r := range t.(*extapi.ActionRestrictionsV1).Rows {
			if r.Key() == entry {
				return r
			}
		}
		return nil
	},
}

// normActions is an allow set as the core keeps it: a copy, nil when empty.
func normActions(allow []string) []string {
	if len(allow) == 0 {
		return nil
	}
	return slices.Clone(allow)
}

// ownsActionRestrictions refuses a table naming an action its namespace
// does not have (ADR 0101 decision 5): a core action outside the
// vocabulary, or one of platform scope on a row of another tenant than the
// default one, whose accounts the role ceiling never lets take it; an
// extension's action the extension does not declare on a route, or a row of
// an extension that declares no action at all. The whole table is refused
// with PLUGIN_WIRE_INVALID, never trimmed. Rows of an
// account outside the row's tenant are not refused: they match nothing.
func ownsActionRestrictions(o *ownership, table extapi.Table) *extapi.WireError {
	t := table.(*extapi.ActionRestrictionsV1)
	for i, r := range t.Rows {
		if r.Extension != "" && !o.extension(r.Extension) {
			field := "rows." + strconv.Itoa(i) + ".extension"
			return wireError(extapi.ErrorWireInvalid, extapi.ReasonInvalidArgument,
				map[string]any{"object": extapi.TableCapability(extapi.KindActionRestrictions) + "@1", "field": field, "rule": extapi.RuleEnum},
				"pushed %s: extension %s at %s declares no action", extapi.KindActionRestrictions, r.Extension, field)
		}
		for j, name := range r.Allow {
			rule := ""
			if r.Extension == "" {
				a, ok := auth.ParseAction(name)
				switch {
				case !ok:
					rule = extapi.RuleEnum
				case a.Scope() == auth.ScopePlatform && r.TenantID != auth.DefaultTenantID:
					rule = extapi.RuleRelation
				}
			} else if !o.action(r.Extension, name) {
				rule = extapi.RuleEnum
			}
			if rule != "" {
				field := "rows." + strconv.Itoa(i) + ".allow." + strconv.Itoa(j)
				return wireError(extapi.ErrorWireInvalid, extapi.ReasonInvalidArgument,
					map[string]any{"object": extapi.TableCapability(extapi.KindActionRestrictions) + "@1", "field": field, "rule": rule},
					"pushed %s: %s at %s is not an action its namespace has (%s)", extapi.KindActionRestrictions, name, field, rule)
			}
		}
	}
	return nil
}

// restrictionsOf is p's compiled action restrictions by key, nil for a
// part of another kind.
func restrictionsOf(p *part) map[string]extapi.ActionRestriction {
	r, _ := p.compiled.(map[string]extapi.ActionRestriction)
	return r
}

// combineActionRowsLocked is every installed owner's action restrictions
// intersected per key (mergeIntersect), less the rows an override released.
// An owner that is down or no longer verifies counts: a restriction never
// lapses.
func (s *State) combineActionRowsLocked(overrides map[ownerKind]map[string]*Override) map[string]extapi.ActionRestriction {
	out := map[string]extapi.ActionRestriction{}
	for _, p := range s.sortedParts(extapi.KindActionRestrictions, false) {
		ov := overrides[ownerKind{p.owner, extapi.KindActionRestrictions}]
		for key, r := range restrictionsOf(p) {
			if _, released := ov[key]; released {
				continue
			}
			if cur, ok := out[key]; ok {
				cur.Allow = intersect(cur.Allow, r.Allow)
				out[key] = cur
				continue
			}
			out[key] = r
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// compileActionRows is the restrictions the hooks read; nil for none.
func compileActionRows(rows map[string]extapi.ActionRestriction) *auth.ActionRestrictions {
	if len(rows) == 0 {
		return nil
	}
	list := make([]auth.RestrictionRow, 0, len(rows))
	for _, r := range rows {
		list = append(list, auth.RestrictionRow{TenantID: uint(r.TenantID), UserID: uint(r.UserID), Extension: r.Extension, Allow: r.Allow})
	}
	return auth.NewActionRestrictions(list)
}
