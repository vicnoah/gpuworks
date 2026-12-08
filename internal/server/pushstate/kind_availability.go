package pushstate

import (
	"maps"
	"math"
	"slices"
	"strconv"

	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// availabilityKind is the availability table: a grant, each feature key's
// row accepted only from the key's authority (the declaring publisher's
// authority_id for gate:authority, the declaring package for gate:self),
// which narrows to its down access once its owner has been down past its
// grace.
var availabilityKind = &tableKind{
	name:      extapi.KindAvailability,
	class:     extapi.Grant,
	access:    accessByRow,
	merge:     mergeExclusive,
	owns:      ownsAvailability,
	count:     func(t extapi.Table) int { return len(t.(*extapi.AvailabilityV1).Rows) },
	normalize: normalizeAvailability,
	entries: func(t extapi.Table) map[string]any {
		out := map[string]any{}
		for _, r := range t.(*extapi.AvailabilityV1).Rows {
			out[r.Feature] = r
		}
		return out
	},
	rows:    availabilityRows,
	empty:   func() extapi.Table { return &extapi.AvailabilityV1{} },
	load:    loadAvailability,
	compile: func(_ string, t extapi.Table) any { return compileAvailability(t.(*extapi.AvailabilityV1)) },
	next: func(p *part, now int64) int64 {
		next := int64(math.MaxInt64)
		if a := availOf(p); a != nil {
			for _, row := range a.rows {
				next = min(next, nextAfter(len(row.steps), func(i int) int64 { return row.steps[i].at }, now))
			}
		}
		return next
	},
	grace: func(p *part) int {
		if a := availOf(p); a != nil {
			return a.downGraceS
		}
		return 0
	},
	combine: func(s *State, c *Combined, e *combineEnv) { c.avail = s.combineAvailabilityLocked(e.now, e.soon) },
	changed: func(_ *State, prev, c *Combined) ([]uint, bool) {
		return nil, prev == nil || !sameAvailability(prev.avail, c.avail)
	},
	// The keys that answer now and would be locked.
	impact: func(_ *State, with, without *Combined, im *Impact) {
		for _, k := range slices.Sorted(maps.Keys(with.avail)) {
			if with.avail[k].Access == featuregate.Locked {
				continue
			}
			if av, ok := without.avail[k]; !ok || av.Access == featuregate.Locked {
				im.Features = append(im.Features, string(k))
			}
		}
	},
}

type availPart struct {
	downGraceS int
	rows       []availRow
}

type availRow struct {
	key        featuregate.Key
	downAccess featuregate.Access
	steps      []availStep
}

type availStep struct {
	at int64
	av featuregate.Availability
}

// availOf is p's compiled availability, nil for a part of another kind.
func availOf(p *part) *availPart {
	a, _ := p.compiled.(*availPart)
	return a
}

func ownsAvailability(o *ownership, table extapi.Table) *extapi.WireError {
	t := table.(*extapi.AvailabilityV1)
	for i, r := range t.Rows {
		at := "rows." + strconv.Itoa(i)
		if w := o.key(at+".feature", r.Feature, r.Feature); w != nil {
			return w
		}
		for j, st := range r.Steps {
			if w := o.code(at+".steps."+strconv.Itoa(j)+".notice.code", r.Feature, st.Notice); w != nil {
				return w
			}
		}
	}
	return nil
}

func normalizeAvailability(table extapi.Table) extapi.Table {
	t := table.(*extapi.AvailabilityV1)
	out := &extapi.AvailabilityV1{DownGraceS: t.DownGraceS}
	for _, r := range t.Rows {
		row := extapi.AvailabilityRow{Feature: r.Feature, DownAccess: r.DownAccess}
		for _, s := range r.Steps {
			step := extapi.AvailabilityStep{At: normTime(s.At), Access: s.Access, Notice: normNotice(s.Notice), Link: s.Link}
			for _, l := range s.Limits {
				limit := extapi.Limit{Dim: l.Dim, Unlimited: l.Unlimited}
				if l.Max != nil {
					v := *l.Max
					limit.Max = &v
				}
				step.Limits = append(step.Limits, limit)
			}
			row.Steps = append(row.Steps, step)
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

func availabilityRows(owner string, table extapi.Table, keep func(string) bool, params paramRows, r *pstate.Rows) {
	t := table.(*extapi.AvailabilityV1)
	r.Availability = []pstate.AvailabilityTable{{Owner: owner, DownGraceS: t.DownGraceS}}
	for _, row := range t.Rows {
		if !keep(row.Feature) {
			continue
		}
		r.AvailabilityRows = append(r.AvailabilityRows, pstate.AvailabilityRow{Owner: owner, Feature: row.Feature, DownAccess: row.DownAccess})
		for i, s := range row.Steps {
			step := pstate.AvailabilityStep{Owner: owner, Feature: row.Feature, Step: i, AtMS: atMS(s.At), Access: s.Access, Link: s.Link}
			if s.Notice != nil {
				step.NoticeCode = s.Notice.Code
			}
			r.AvailabilitySteps = append(r.AvailabilitySteps, step)
			params.add(row.Feature, pstate.StepSlot(i), s.Notice)
			for _, l := range s.Limits {
				limit := pstate.AvailabilityLimit{Owner: owner, Feature: row.Feature, Step: i, Dim: l.Dim, Unlimited: l.Unlimited}
				if l.Max != nil {
					limit.Max = *l.Max
				}
				r.AvailabilityLimits = append(r.AvailabilityLimits, limit)
			}
		}
	}
}

func loadAvailability(r *pstate.Rows, l *loader) {
	avail := func(owner string) *extapi.AvailabilityV1 {
		t, _ := l.table(owner, extapi.KindAvailability).(*extapi.AvailabilityV1)
		return t
	}
	for _, h := range r.Availability {
		if t := avail(h.Owner); t != nil {
			t.DownGraceS = h.DownGraceS
		}
	}
	rowAt := map[[2]string]int{}
	for _, row := range r.AvailabilityRows {
		if t := avail(row.Owner); t != nil {
			rowAt[[2]string{row.Owner, row.Feature}] = len(t.Rows)
			t.Rows = append(t.Rows, extapi.AvailabilityRow{Feature: row.Feature, DownAccess: row.DownAccess})
		}
	}
	for _, s := range r.AvailabilitySteps {
		t, i, ok := avail(s.Owner), 0, false
		if t != nil {
			i, ok = rowAt[[2]string{s.Owner, s.Feature}]
		}
		if !ok {
			continue
		}
		t.Rows[i].Steps = append(t.Rows[i].Steps, extapi.AvailabilityStep{
			At: timeOf(s.AtMS), Access: s.Access, Link: s.Link,
			Notice: l.notice(s.Owner, extapi.KindAvailability, s.Feature, pstate.StepSlot(s.Step), s.NoticeCode),
		})
	}
	for _, lim := range r.AvailabilityLimits {
		t, i, ok := avail(lim.Owner), 0, false
		if t != nil {
			i, ok = rowAt[[2]string{lim.Owner, lim.Feature}]
		}
		if !ok || lim.Step >= len(t.Rows[i].Steps) {
			continue
		}
		limit := extapi.Limit{Dim: lim.Dim, Unlimited: lim.Unlimited}
		if !lim.Unlimited {
			v := lim.Max
			limit.Max = &v
		}
		st := &t.Rows[i].Steps[lim.Step]
		st.Limits = append(st.Limits, limit)
	}
}

// accessOf is the gate's access for a wire access level.
func accessOf(s string) featuregate.Access {
	switch s {
	case extapi.AccessFull:
		return featuregate.Full
	case extapi.AccessReadOnly:
		return featuregate.ReadOnly
	case extapi.AccessLocked:
		return featuregate.Locked
	}
	return featuregate.Hidden
}

func compileAvailability(t *extapi.AvailabilityV1) *availPart {
	out := &availPart{downGraceS: t.DownGraceS, rows: make([]availRow, 0, len(t.Rows))}
	for _, r := range t.Rows {
		row := availRow{key: featuregate.Key(r.Feature), downAccess: accessOf(r.DownAccess), steps: make([]availStep, 0, len(r.Steps))}
		for _, s := range r.Steps {
			av := featuregate.Availability{Access: accessOf(s.Access), Notice: productError(s.Notice, "feature "+r.Feature), Link: s.Link}
			for _, l := range s.Limits {
				limit := featuregate.Limit{Dim: l.Dim, Unlimited: l.Unlimited}
				if l.Max != nil {
					limit.Max = *l.Max
				}
				av.Limits = append(av.Limits, limit)
			}
			row.steps = append(row.steps, availStep{at: timeMS(s.At), av: av})
		}
		out.rows = append(out.rows, row)
	}
	return out
}

// combineAvailabilityLocked is every declared key's availability at now:
// the row of the owner that answers for the key (mergeExclusive), at the
// step in force, narrowed to the row's down access once its owner has been
// down past its grace; a key no row answers for is locked as absent, and a
// key declared without a gate is full.
func (s *State) combineAvailabilityLocked(now int64, soon func(int64)) map[featuregate.Key]featuregate.Availability {
	out := make(map[featuregate.Key]featuregate.Availability, len(s.reg.decls))
	for k, d := range s.reg.decls {
		if d.gate == extapi.GateNone {
			out[k] = featuregate.Availability{Access: featuregate.Full}
			continue
		}
		out[k] = featuregate.Availability{Access: featuregate.Locked, Notice: messages.NewProductError(messages.ErrorFeatureProviderAbsent,
			"nothing on this server answers for feature "+string(k), map[string]any{"feature": string(k)})}
	}
	for _, p := range s.sortedParts(extapi.KindAvailability, true) {
		pkg := s.reg.pkgs[p.owner]
		clampAt := s.clampAtLocked(p.owner)
		soon(clampAt)
		for _, row := range availOf(p).rows {
			if !s.reg.answers(p.owner, pkg.Publisher, row.key) {
				continue
			}
			steps := row.steps
			at := func(i int) int64 { return steps[i].at }
			soon(nextAfter(len(steps), at, now))
			i := stepAt(len(steps), at, now)
			if i < 0 {
				continue
			}
			av := steps[i].av
			if now >= clampAt && av.Access > row.downAccess {
				av.Access = row.downAccess
				av.Notice = messages.NewProductError(messages.ErrorPluginUnavailable,
					"feature "+string(row.key)+" is limited because plugin "+p.owner+" has been down longer than its grace",
					map[string]any{"plugin": p.owner, "feature": string(row.key)})
			}
			out[row.key] = av
		}
	}
	return out
}

func sameAvailability(a, b map[featuregate.Key]featuregate.Availability) bool {
	if len(a) != len(b) {
		return false
	}
	for k, x := range a {
		y, ok := b[k]
		if !ok || x.Access != y.Access || x.Link != y.Link || !slices.Equal(x.Limits, y.Limits) || !sameNotice(x.Notice, y.Notice) {
			return false
		}
	}
	return true
}
