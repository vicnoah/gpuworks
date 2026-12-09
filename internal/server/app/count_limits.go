package app

import (
	"context"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/countlimit"
	"gpuworks.ai/gpuworks/internal/server/leaderterm"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/planning"
)

// countLimits is the server's one counter of what each tenant holds of the
// dimensions a count limit counts (ADR 0102 decision 2), made the first
// time it is asked for (New, for the controller's launch gate). The limits
// are pushed state's, read with one atomic load each time; before the
// extensions start, and without pushed state, there are none, and the
// counter reads nothing.
func (a *App) countLimits() *countlimit.Counter {
	if a.counts == nil {
		a.counts = countlimit.New(countlimit.Config{
			Limits: a.pushedCountLimits,
			Read:   func(context.Context) (map[uint]countlimit.Usage, error) { return planning.CountLimitUsage(a.store) },
			// The instance and deployment rows are what the usage is
			// counted from; their topics' generations move with every
			// change of them.
			Changed: func() uint64 { return a.bus.Generation("instance") + a.bus.Generation("deployment") },
			Log:     a.log.With("component", "count_limits"),
		})
	}
	return a.counts
}

// pushedCountLimits are the count limits pushed state holds now; nil
// before the extensions started or while no row is in force.
func (a *App) pushedCountLimits() *countlimit.Limits {
	if a.ext == nil {
		return nil
	}
	if state := a.ext.state.Load(); state != nil {
		return state.CountLimits()
	}
	return nil
}

// startCountLimits counts the usage once before the controller places
// anything, when a limit is in force at start (ADR 0102 decision 2), and
// adds the counter's service, which counts again at most once a second
// while a limit is in force, when this process's bus moved, and at least
// once a minute (countlimit.DefaultMaxAge), since the bus does not carry
// the other members' writes. Every member counts for itself: the API on
// any member judges writes against it, and it only reads the store. A
// failed first count is logged and not fatal: until a count succeeds a
// launch of a limited tenant waits, and no write is refused on nothing.
func (set *extensionSet) startCountLimits(a *App) {
	if set.state.Load() == nil {
		return
	}
	counter := a.countLimits()
	if err := counter.Rebuild(context.Background()); err != nil {
		a.log.Warn("count the usage the count limits are judged on", "err", err)
	}
	set.services = append(set.services, leaderterm.Every("count_limits",
		"each member judges the deployment writes it serves against what the tenants hold, reading the store when its own bus moves and at least once a minute for the other members' writes; it only reads", counter.Run))
}

// countLimitsView is the counter as the API and the modules read it: the
// writes' checks, and each tenant's limits as DTOs.
type countLimitsView struct{ *countlimit.Counter }

// TenantLimits answers api.CountLimits: tenant's limits and what it holds,
// computed by the counter; ready is false before the first count.
func (v countLimitsView) TenantLimits(tenant uint) ([]dto.CountLimit, bool) {
	entries, ready := v.View(tenant)
	return countLimitDTOs(entries), ready
}

func countLimitDTOs(entries []countlimit.Entry) []dto.CountLimit {
	if entries == nil {
		return nil
	}
	out := make([]dto.CountLimit, len(entries))
	for i, e := range entries {
		out[i] = dto.CountLimit{Dimension: e.Dimension.String(), GPUModel: e.GPUModel, Level: countlimit.LevelTenant,
			Limit: e.Max, Used: e.Used, Available: e.Available, OverBy: e.OverBy}
		if n := e.Notice; n != nil {
			out[i].Notice = &dto.CountLimitNotice{Code: n.Code, Params: n.Params}
		}
	}
	return out
}

// errCountLimitsNotRead is a read of the limits before the first count.
var errCountLimitsNotRead = messages.NewProductError(messages.ErrorCountLimitsNotRead,
	"what the tenants hold is being counted; read the limits again in a second", nil)

// Limits are the count limits of the tenant of the request ctx is
// serving, with what the tenant holds of each (ADR 0102 decision 6): the
// read is bounded by the caller of that request (ADR 0094 decision 9.4).
// Without a caller (a module's own goroutine) it is refused with
// HOST_READ_CALLER_REQUIRED; a read across tenants is
// LimitsAcrossTenants. Empty when no limit binds the tenant.
func (h *Host) Limits(ctx context.Context) ([]dto.CountLimit, error) {
	claims, ok := auth.ClaimsFrom(ctx)
	if !ok {
		return nil, messages.NewProductError(messages.ErrorHostReadCallerRequired,
			"the read is bounded by the caller of the request it serves; this context carries none", map[string]any{"read": "limits"})
	}
	tenant := claims.TenantID
	if tenant == 0 {
		tenant = auth.DefaultTenantID
	}
	entries, ready := h.app.countLimits().View(tenant)
	if !ready {
		return nil, errCountLimitsNotRead
	}
	out := countLimitDTOs(entries)
	if out == nil {
		out = []dto.CountLimit{}
	}
	return out, nil
}

// MaxLimitsPage bounds a page of LimitsAcrossTenants.
const MaxLimitsPage = 500

// LimitsAcrossTenants is one page of every tenant's count limits, by
// tenant id from the first after after (0 for the start), at most limit
// tenants (1 to MaxLimitsPage), with the cursor of the next page (0
// for the last): the platform's read for a module's own work (ADR 0094
// decision 9.3). Only tenants with a limit are listed; the whole
// installation is never returned at once.
func (h *Host) LimitsAcrossTenants(_ context.Context, after uint, limit int) ([]dto.TenantCountLimits, uint, error) {
	limit = min(max(limit, 1), MaxLimitsPage)
	page, next, ready := h.app.countLimits().ViewAcrossTenants(after, limit)
	if !ready {
		return nil, 0, errCountLimitsNotRead
	}
	out := make([]dto.TenantCountLimits, len(page))
	for i, p := range page {
		out[i] = dto.TenantCountLimits{TenantID: p.Tenant, Limits: countLimitDTOs(p.Entries)}
	}
	return out, next, nil
}
