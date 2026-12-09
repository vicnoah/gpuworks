package countlimit

import "slices"

// Entry is one limit in force with what its tenant holds of it now: the
// last read plus the launches let through since, in the dimension's unit.
// Available is what is left under the limit; OverBy what is held past it
// (a limit lowered below what runs, which only refuses new work).
type Entry struct {
	Limit
	Used, Available, OverBy int64
}

// TenantView is one tenant's entries.
type TenantView struct {
	Tenant  uint
	Entries []Entry
}

// View is tenant's entries, ordered by dimension then GPU model; nil when
// it has no limit. ready is false while the usage has not been read since
// a limit came into force: the figures would be guesses, so there are none.
func (c *Counter) View(tenant uint) (entries []Entry, ready bool) {
	limits := c.cfg.Limits()
	t := limits.tenant(tenant)
	if t == nil {
		return nil, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := c.usage.Load()
	if snap == nil {
		return nil, false
	}
	return c.entriesLocked(snap, tenant, t), true
}

// ViewAcrossTenants is the entries of at most limit tenants with a limit,
// from the first tenant after the cursor after (0 for the start), and the
// cursor of the next page (0 when there is none).
func (c *Counter) ViewAcrossTenants(after uint, limit int) (page []TenantView, next uint, ready bool) {
	limits := c.cfg.Limits()
	tenants := limits.Tenants()
	start, _ := slices.BinarySearch(tenants, after+1)
	if after == 0 {
		start = 0
	}
	end := min(start+max(limit, 0), len(tenants))
	if start >= end {
		return nil, 0, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := c.usage.Load()
	if snap == nil {
		return nil, 0, false
	}
	page = make([]TenantView, 0, end-start)
	for _, tenant := range tenants[start:end] {
		page = append(page, TenantView{Tenant: tenant, Entries: c.entriesLocked(snap, tenant, limits.tenant(tenant))})
	}
	if end < len(tenants) {
		next = tenants[end-1]
	}
	return page, next, true
}

func (c *Counter) entriesLocked(snap *snapshot, tenant uint, t *tenantLimits) []Entry {
	used, pending := snap.of(tenant), c.pendingOf(tenant)
	out := make([]Entry, len(t.rows))
	for i := range t.rows {
		l := &t.rows[i]
		u := l.used(used) + l.used(pending)
		if l.Dimension == GPUMemoryMiB {
			u = ceilMiB(used.MemoryBytes + pending.MemoryBytes)
		}
		out[i] = Entry{Limit: *l, Used: u, Available: max(l.Max-u, 0), OverBy: max(u-l.Max, 0)}
	}
	return out
}
