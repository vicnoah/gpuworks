package controller

import (
	"time"

	"gpuworks.ai/gpuworks/internal/server/countlimit"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// CountLimiter answers a launch against its tenant's count limits
// (countlimit.Counter): whether the tenant has a limit at all, then the
// launch admitted and counted as pending, refused, or asked to wait for the
// usage's first read.
type CountLimiter interface {
	LaunchLimited(tenant uint) bool
	Admit(tenant uint, a countlimit.Ask) (r countlimit.Reservation, refused *countlimit.Refusal, ready bool)
	AdmitReplacing(tenant uint, a, credit countlimit.Ask) (r countlimit.Reservation, refused *countlimit.Refusal, ready bool)
	Check(tenant uint, a countlimit.Ask) *countlimit.Refusal
	Commit(r countlimit.Reservation)
	Release(r countlimit.Reservation)
}

// countLimitReadWait is how soon a launch that waited for the usage's first
// read is tried again: the counter reads within its floor of a second.
const countLimitReadWait = 2 * time.Second

// admitCounts answers a planned generation against its tenant's count
// limits (ADR 0102 decision 3.2), before any external resource is reserved
// or any row written: the generation's cards (by GPU model) and memory as
// the card ledger charges them. A refused generation records
// count_limit_reached once per window, like every refusal, writes nothing,
// and is looked at again after groupPollInterval; one waiting for the
// usage's first read, after countLimitReadWait. Nothing running is ever
// stopped to make room. A drain's replacement is judged on what it holds
// beyond replaced, the instances it takes over from (replacedAsk): moving
// work off a node is not growth. ok is false when the generation must not
// be written; otherwise r is what the launch commits once its rows are
// written or releases when they are not.
func (c *Controller) admitCounts(dep *store.Deployment, launches []rankLaunch, insts []*store.Instance, replaced []store.Instance) (r countlimit.Reservation, ok bool) {
	counts, tenant := c.gates.Counts, uint(dep.TenantID)
	if counts == nil || !counts.LaunchLimited(tenant) {
		return countlimit.Reservation{}, true
	}
	nodes := make([]*store.Node, len(launches))
	for i := range launches {
		nodes[i] = launches[i].node
	}
	ask := planning.LaunchAsk(dep, nodes, insts)
	var (
		refused *countlimit.Refusal
		ready   bool
	)
	if len(replaced) > 0 {
		r, refused, ready = counts.AdmitReplacing(tenant, ask, c.replacedAsk(dep, replaced))
	} else {
		r, refused, ready = counts.Admit(tenant, ask)
	}
	switch {
	case !ready:
		c.q.addAfter(depKey(dep.ID), countLimitReadWait)
		return r, false
	case refused != nil:
		c.recordRefusal(dep, scheduler.Reason{Code: scheduler.ReasonCountLimitReached, Params: refused.ReasonParams()}, nil, nil)
		c.q.addAfter(depKey(dep.ID), groupPollInterval)
		return r, false
	}
	return r, true
}

// countsBind reports whether a count limit a launch counts against binds
// dep's tenant: one atomic load and a map lookup.
func (c *Controller) countsBind(dep *store.Deployment) bool {
	return c.gates.Counts != nil && c.gates.Counts.LaunchLimited(uint(dep.TenantID))
}

// blockedByCounts reports whether dep's tenant's count limits refuse a
// replica like release, judged in full: what keeps a drain short of the
// replicas it asks for, when its replacement already runs, from being
// filled before release is released (node_drain.go).
func (c *Controller) blockedByCounts(dep *store.Deployment, release store.Instance) bool {
	return c.countsBind(dep) && c.gates.Counts.Check(uint(dep.TenantID), c.replacedAsk(dep, []store.Instance{release})) != nil
}

// replacedAsk is what replaced, the instances a drain's replacement of
// dep takes over from, hold now (planning.ReplacedAsk). Their nodes are
// read here, only for a launch that replaces and whose tenant a limit
// binds; a node that cannot be read credits nothing, so the launch is
// judged in full.
func (c *Controller) replacedAsk(dep *store.Deployment, replaced []store.Instance) countlimit.Ask {
	nodes := make([]*store.Node, len(replaced))
	insts := make([]*store.Instance, len(replaced))
	for i := range replaced {
		insts[i] = &replaced[i]
		node, err := c.store.NodeByID(replaced[i].NodeID)
		if err != nil {
			c.log.Warn("read the node of a replaced instance; its replacement is judged in full", "dep", dep.ID, "instance", replaced[i].UUID, "err", err)
			return countlimit.Ask{}
		}
		nodes[i] = node
	}
	return planning.ReplacedAsk(dep, nodes, insts)
}

// replace records that the launch of the drain unit ref takes over from
// inst.
func (d *unitDeployment) replace(ref unitRef, insts ...store.Instance) {
	if d.replaces == nil {
		d.replaces = map[unitRef][]store.Instance{}
	}
	d.replaces[ref] = insts
}

// resolveSurges records, for each multi-node or PD unit a drain starts
// beside another (surgeFrom), the instances of the unit it replaces as
// match found them: its leader and followers. A unit whose leader a
// replacement among insts already names (Instance.ReplacesInstance, read
// again in a new term, which chooses the move again) records nothing, so
// a second replacement is judged in full.
func (d *unitDeployment) resolveSurges(match planning.UnitMatch, insts []store.Instance) {
	for ref, from := range d.surgeFrom {
		for _, slot := range match.Slots {
			if unitRefOf(slot.Unit) != from || slot.Inst == nil || replacementOf(slot.Inst.UUID, insts) != replacementNone {
				continue
			}
			insts := []store.Instance{*slot.Inst}
			for _, f := range slot.Followers {
				if f != nil {
					insts = append(insts, *f)
				}
			}
			d.replace(ref, insts...)
		}
	}
}

// settleCounts commits r when the generation's rows were (or may have
// been) written, and releases it otherwise.
func (c *Controller) settleCounts(r countlimit.Reservation, written bool) {
	if c.gates.Counts == nil {
		return
	}
	if written {
		c.gates.Counts.Commit(r)
		return
	}
	c.gates.Counts.Release(r)
}
