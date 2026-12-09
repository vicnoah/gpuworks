package countlimit

import (
	"slices"
	"strconv"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// mib is a mebibyte.
const mib = 1 << 20

// Usage is what one tenant holds of every dimension.
type Usage struct {
	// Cards are the cards its live instances hold; CardsByModel the same
	// by GPU model (the value of gpuworks.ai/gpu-model), nil when none.
	Cards        int64
	CardsByModel map[string]int64
	// MemoryBytes is the GPU memory its live instances hold.
	MemoryBytes int64
	// Deployments are its deployments not being deleted.
	Deployments int64
}

// add adds a to u, cards of every model included.
func (u *Usage) add(a *Ask, sign int64) {
	u.Cards += sign * a.Cards
	u.MemoryBytes += sign * a.MemoryBytes
	u.Deployments += sign * a.Deployments
	for _, m := range a.Models {
		if u.CardsByModel == nil {
			u.CardsByModel = map[string]int64{}
		}
		u.CardsByModel[m.Model] += sign * m.Cards
	}
}

// ModelCards are cards of one GPU model.
type ModelCards struct {
	Model string
	Cards int64
}

// Ask is what new work would add: a launch's instances, or a write's least
// estimate of them. A dimension it asks none of is never refused.
type Ask struct {
	Cards int64
	// Models are the cards among Cards whose GPU model is known, by model,
	// each model at most once.
	Models      []ModelCards
	MemoryBytes int64
	Deployments int64
}

// modelCards are the cards a asks of model.
func (a *Ask) modelCards(model string) int64 {
	for _, m := range a.Models {
		if m.Model == model {
			return m.Cards
		}
	}
	return 0
}

// Less is what a asks beyond b, each dimension and each GPU model at
// least nothing: a launch that replaces instances on their way out is
// judged on what it holds beyond them (ADR 0102 decision 3.2). Cards of a
// model b does not hold are asked in full.
func (a Ask) Less(b Ask) Ask {
	out := Ask{Cards: max(a.Cards-b.Cards, 0), MemoryBytes: max(a.MemoryBytes-b.MemoryBytes, 0), Deployments: max(a.Deployments-b.Deployments, 0)}
	for _, m := range a.Models {
		if n := m.Cards - b.modelCards(m.Model); n > 0 {
			out.Models = append(out.Models, ModelCards{Model: m.Model, Cards: n})
		}
	}
	return out
}

// Refusal is a limit new work would exceed, with the figures. Used counts
// what the last rebuild read and the launches let through since.
type Refusal struct {
	Limit
	Used, Asked int64
}

// refuse is the first of t's limits that used plus a would exceed, nil
// when none: each limit compares the tenant's use with what a asks of it.
// It allocates nothing.
func (t *tenantLimits) refuse(used, pending *Usage, a *Ask) *Refusal {
	if t == nil {
		return nil
	}
	if t.cards >= 0 && a.Cards > 0 {
		if r := over(&t.rows[t.cards], used.Cards+pending.Cards, a.Cards); r != nil {
			return r
		}
	}
	for _, m := range a.Models {
		if i, ok := t.byModel[m.Model]; ok && m.Cards > 0 {
			if r := over(&t.rows[i], used.CardsByModel[m.Model]+pending.CardsByModel[m.Model], m.Cards); r != nil {
				return r
			}
		}
	}
	if t.memory >= 0 && a.MemoryBytes > 0 {
		if r := over(&t.rows[t.memory], ceilMiB(used.MemoryBytes+pending.MemoryBytes), ceilMiB(a.MemoryBytes)); r != nil {
			return r
		}
	}
	if t.deployments >= 0 && a.Deployments > 0 {
		if r := over(&t.rows[t.deployments], used.Deployments+pending.Deployments, a.Deployments); r != nil {
			return r
		}
	}
	return nil
}

// credited is what a launch asking a, replacing what credit holds, is
// judged on under each of t's limits: a.Less(credit) in a limit used and
// pending are within, a in full in one they are already past.
func (t *tenantLimits) credited(used, pending *Usage, a, credit Ask) Ask {
	out := a.Less(credit)
	if t.cards >= 0 && used.Cards+pending.Cards > t.rows[t.cards].Max {
		out.Cards = a.Cards
	}
	for model, i := range t.byModel {
		if used.CardsByModel[model]+pending.CardsByModel[model] <= t.rows[i].Max {
			continue
		}
		full := a.modelCards(model)
		out.Models = slices.DeleteFunc(out.Models, func(m ModelCards) bool { return m.Model == model })
		if full > 0 {
			out.Models = append(out.Models, ModelCards{Model: model, Cards: full})
		}
	}
	if t.memory >= 0 && ceilMiB(used.MemoryBytes+pending.MemoryBytes) > t.rows[t.memory].Max {
		out.MemoryBytes = a.MemoryBytes
	}
	return out
}

// over refuses asked more of l's dimension when used already holds so much
// that the sum passes l.Max.
func over(l *Limit, used, asked int64) *Refusal {
	if used+asked <= l.Max {
		return nil
	}
	return &Refusal{Limit: *l, Used: used, Asked: asked}
}

func ceilMiB(bytes int64) int64 {
	if bytes <= 0 {
		return 0
	}
	return (bytes + mib - 1) / mib
}

// used is what u holds of l's dimension, in the dimension's unit.
func (l *Limit) used(u *Usage) int64 {
	if u == nil {
		return 0
	}
	switch {
	case l.Dimension == Cards && l.GPUModel != "":
		return u.CardsByModel[l.GPUModel]
	case l.Dimension == Cards:
		return u.Cards
	case l.Dimension == GPUMemoryMiB:
		return ceilMiB(u.MemoryBytes)
	case l.Dimension == Deployments:
		return u.Deployments
	}
	return 0
}

// Refusal is the refusal of asked more under l with used held, for a
// count made elsewhere (the store's, in the transaction that inserts a
// deployment).
func (l Limit) Refusal(used, asked int64) *Refusal {
	return &Refusal{Limit: l, Used: used, Asked: asked}
}

// ReasonParams are the refusal's parameters as a launch records them
// (scheduler reason count_limit_reached): dimension, gpu_model when the
// limit has one, level, limit, used and asked.
func (r *Refusal) ReasonParams() map[string]any {
	p := map[string]any{
		"dimension": r.Dimension.String(), "level": LevelTenant,
		"limit": r.Max, "used": r.Used, "asked": r.Asked,
	}
	if r.GPUModel != "" {
		p["gpu_model"] = r.GPUModel
	}
	return p
}

// ProductError is the refusal of a write: LIMIT_EXCEEDED with the reason's
// parameters and the owner's notice, when it pushed one.
func (r *Refusal) ProductError() *messages.ProductError {
	p := r.ReasonParams()
	if n := r.Notice; n != nil {
		notice := map[string]any{"code": n.Code}
		if len(n.Params) > 0 {
			notice["params"] = n.Params
		}
		p["notice"] = notice
	}
	what := r.Dimension.String()
	if r.GPUModel != "" {
		what += " of " + r.GPUModel
	}
	return messages.NewProductError(messages.ErrorLimitExceeded,
		"the tenant's limit of "+strconv.FormatInt(r.Max, 10)+" "+what+" is reached: "+
			strconv.FormatInt(r.Used, 10)+" held, "+strconv.FormatInt(r.Asked, 10)+" more asked", p)
}
