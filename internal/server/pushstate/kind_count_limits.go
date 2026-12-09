package pushstate

import (
	"reflect"
	"slices"
	"strconv"

	"gpuworks.ai/gpuworks/internal/server/countlimit"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// countLimitsKind is the count limits table (ADR 0102 decision 1): the most
// of a counted dimension one tenant may hold. Several owners' rows of one
// key (tenant, dimension, GPU model) combine by the lowest max (mergeMin),
// so installing a module never loosens another's limit. It needs the
// administrator's approved push:count_limits, which today only a compiled
// module's declaration gives (extapi keeps the kind out of the plugin
// vocabulary). Its rows never lapse: an owner that is down keeps them in
// force, and only a withdrawal, a clear or an override of a row (deleted,
// or raised) releases one. The counting itself is package countlimit's;
// this kind only compiles what is in force.
var countLimitsKind = &tableKind{
	name:        extapi.KindCountLimits,
	class:       extapi.Restrict,
	access:      accessApproved,
	merge:       mergeMin,
	modulesOnly: true,
	owns:        ownsCountLimits,
	count:       func(t extapi.Table) int { return len(t.(*extapi.CountLimitsV1).Rows) },
	normalize: func(table extapi.Table) extapi.Table {
		t := table.(*extapi.CountLimitsV1)
		out := &extapi.CountLimitsV1{}
		for _, r := range t.Rows {
			out.Rows = append(out.Rows, extapi.CountLimit{TenantID: r.TenantID, Dimension: r.Dimension, GPUModel: r.GPUModel, Max: copyInt(r.Max), Notice: normNotice(r.Notice)})
		}
		slices.SortFunc(out.Rows, extapi.CompareCountLimits)
		return out
	},
	entries: func(t extapi.Table) map[string]any {
		out := map[string]any{}
		for _, r := range t.(*extapi.CountLimitsV1).Rows {
			out[r.Key()] = r
		}
		return out
	},
	rows: func(owner string, table extapi.Table, keep func(string) bool, params paramRows, r *pstate.Rows) {
		for _, row := range table.(*extapi.CountLimitsV1).Rows {
			key := row.Key()
			if !keep(key) {
				continue
			}
			code := ""
			if row.Notice != nil {
				code = row.Notice.Code
			}
			r.CountLimits = append(r.CountLimits, pstate.CountLimit{Owner: owner, TenantID: int64(row.TenantID), Dimension: row.Dimension,
				GPUModel: row.GPUModel, Max: *row.Max, NoticeCode: code})
			params.add(key, pstate.SlotLimit, row.Notice)
		}
	},
	empty: func() extapi.Table { return &extapi.CountLimitsV1{} },
	load: func(r *pstate.Rows, l *loader) {
		for _, c := range r.CountLimits {
			if t, ok := l.table(c.Owner, extapi.KindCountLimits).(*extapi.CountLimitsV1); ok {
				row := extapi.CountLimit{TenantID: uint64(c.TenantID), Dimension: c.Dimension, GPUModel: c.GPUModel, Max: copyInt(&c.Max)}
				row.Notice = l.notice(c.Owner, extapi.KindCountLimits, row.Key(), pstate.SlotLimit, c.NoticeCode)
				t.Rows = append(t.Rows, row)
			}
		}
	},
	compile: func(_ string, table extapi.Table) any {
		t := table.(*extapi.CountLimitsV1)
		out := make(map[string]countlimit.Limit, len(t.Rows))
		for _, r := range t.Rows {
			d, ok := countlimit.ParseDimension(r.Dimension)
			if !ok {
				continue // refused at intake; a stored row of another build matches nothing
			}
			l := countlimit.Limit{Tenant: uint(r.TenantID), Dimension: d, GPUModel: r.GPUModel, Max: *r.Max}
			if r.Notice != nil {
				l.Notice = &countlimit.Notice{Code: r.Notice.Code}
				if len(r.Notice.Params) > 0 {
					l.Notice.Params = map[string]any(r.Notice.Params)
				}
			}
			out[r.Key()] = l
		}
		return out
	},
	combine: func(s *State, c *Combined, e *combineEnv) {
		// Rows do not follow the clock: a recombination for a step, a
		// grace or an owner going down reuses them.
		if e.prev != nil && !e.dirty {
			c.countRows, c.countLimits = e.prev.countRows, e.prev.countLimits
			return
		}
		c.countRows = s.combineCountLimitsLocked(e.overrides)
		c.countLimits = compileCountLimits(c.countRows)
	},
	// A change of a limit changes what the limits read shows.
	changed: func(_ *State, prev, c *Combined) ([]uint, bool) {
		if prev == nil {
			return nil, len(c.countRows) > 0
		}
		return nil, !reflect.DeepEqual(prev.countRows, c.countRows)
	},
	// No impact: only a compiled module pushes the kind, and a compiled
	// module is never uninstalled.
	override: func(p *part, req OverrideRequest, _ int64) *messages.ProductError {
		l, ok := countLimitsOf(p)[req.Entry]
		switch {
		case !ok:
			return overrideRejected(req, "no_entry", "the extension sets no count limit of that tenant, dimension and GPU model")
		case req.Action == OverrideDelete && req.Value == nil:
		case req.Action == OverrideLoosen && req.Value != nil:
			if *req.Value <= l.Max {
				return overrideRejected(req, "not_looser", "an override only raises a limit")
			}
		default:
			return overrideRejected(req, "action", "delete takes no value; loosen takes the raised limit")
		}
		return nil
	},
	entryValue: func(t extapi.Table, entry string) any {
		for _, r := range t.(*extapi.CountLimitsV1).Rows {
			if r.Key() == entry {
				return *r.Max
			}
		}
		return nil
	},
}

// ownsCountLimits refuses a table naming a dimension the core does not
// count, a GPU model on a dimension that takes none, or a notice code the
// pusher does not list. The whole table is refused with
// PLUGIN_WIRE_INVALID, never trimmed: an older core never silently ignores
// a limit it does not understand (ADR 0102 decision 1). A row of a tenant
// that does not exist is not refused: it matches nothing.
func ownsCountLimits(o *ownership, table extapi.Table) *extapi.WireError {
	t := table.(*extapi.CountLimitsV1)
	for i, r := range t.Rows {
		at := "rows." + strconv.Itoa(i)
		field := ""
		switch d, ok := countlimit.ParseDimension(r.Dimension); {
		case !ok:
			field = at + ".dimension"
		case r.GPUModel != "" && !d.TakesGPUModel():
			field = at + ".gpu_model"
		}
		if field != "" {
			return wireError(extapi.ErrorWireInvalid, extapi.ReasonInvalidArgument,
				map[string]any{"object": extapi.TableCapability(extapi.KindCountLimits) + "@1", "field": field, "rule": extapi.RuleEnum},
				"pushed %s: row %s at %s is not a dimension the core counts, or takes no GPU model", extapi.KindCountLimits, r.Key(), field)
		}
		if r.Notice != nil {
			if w := o.code(at+".notice.code", r.Key(), r.Notice); w != nil {
				return w
			}
		}
	}
	return nil
}

// countLimitsOf is p's compiled count limits by key, nil for a part of
// another kind.
func countLimitsOf(p *part) map[string]countlimit.Limit {
	l, _ := p.compiled.(map[string]countlimit.Limit)
	return l
}

// combineCountLimitsLocked is every installed owner's count limits combined
// per key by the lowest max (mergeMin; on a tie the owner first by id keeps
// its notice), after the overrides: a deleted row is released, a raised one
// counts at its raised max. An owner that is down or no longer verifies
// counts: a limit never lapses.
func (s *State) combineCountLimitsLocked(overrides map[ownerKind]map[string]*Override) map[string]countlimit.Limit {
	out := map[string]countlimit.Limit{}
	for _, p := range s.sortedParts(extapi.KindCountLimits, false) {
		ov := overrides[ownerKind{p.owner, extapi.KindCountLimits}]
		for key, l := range countLimitsOf(p) {
			if o := ov[key]; o != nil {
				if o.Action == OverrideDelete {
					continue
				}
				if o.Value != nil && *o.Value > l.Max {
					l.Max = *o.Value
				}
			}
			if cur, ok := out[key]; ok && cur.Max <= l.Max {
				continue
			}
			out[key] = l
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// compileCountLimits is the limits the counter reads; nil for none.
func compileCountLimits(rows map[string]countlimit.Limit) *countlimit.Limits {
	if len(rows) == 0 {
		return nil
	}
	list := make([]countlimit.Limit, 0, len(rows))
	for _, l := range rows {
		list = append(list, l)
	}
	return countlimit.NewLimits(list)
}
