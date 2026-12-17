package app

import (
	"context"
	"time"

	"gpuworks.ai/gpuworks/internal/server/rollup"
)

// The replicated token usage's maintenance: its day roll-ups and its
// retention. Only the leader runs it (the usage_rollup worker); each member's
// own stats.db is maintained by opsStats.run.

// runUsageMaintenance rolls up the replicated token usage's finished days
// and applies the data retention setting to it, once a leadership term
// begins, every maintainEvery (retention every retainEvery) after, and when
// the setting changes, until ctx ends. Only the leader runs it: the rows are
// the cluster's, so one member keeps them.
func (o *opsStats) runUsageMaintenance(ctx context.Context) {
	tick := time.NewTicker(maintainEvery)
	defer tick.Stop()
	var through rollup.Day
	var retained time.Time
	force := true
	for {
		o.rollupUsageDays(ctx, &through)
		if force || o.now().Sub(retained) >= retainEvery {
			retained = o.now()
			o.retainUsage(ctx)
		}
		select {
		case <-ctx.Done():
			// What this term reported is not this member's to report once
			// another member leads.
			o.mu.Lock()
			o.last.usageRollupErr, o.last.usageRetainErr = "", ""
			o.mu.Unlock()
			return
		case <-tick.C:
			force = false
		case <-o.usageKick:
			force = true
		}
	}
}

// rollupUsageDays is rollupDays for the replicated token usage, on the
// leader. through is the term's own: a new term looks again from the
// retention's start, since another member may have led in between.
func (o *opsStats) rollupUsageDays(ctx context.Context, through *rollup.Day) {
	err := o.rollupEach(ctx, o.Retention().UsageHourlyDays, through, o.rollupUsageDay)
	o.mu.Lock()
	o.last.usageRollupErr = errText(err)
	o.mu.Unlock()
	if err != nil && ctx.Err() == nil {
		o.log.Warn("token usage day roll-up failed", "err", err)
	}
}

// rollupUsageDay rolls up one day of the replicated token usage. Only the
// leader does (runUsageMaintenance, the backfill and the API that rebuilds
// history all run there): the day's rows and its rolled mark are the
// cluster's.
func (o *opsStats) rollupUsageDay(ctx context.Context, day rollup.Day, loc *time.Location, force bool) error {
	first, _ := day.HoursOf(loc)
	usageKept := first >= o.now().Add(-time.Duration(o.Retention().UsageHourlyDays)*24*time.Hour).UnixMilli()
	if rolled, err := o.term.UsageDayRolled(ctx, day); err != nil {
		return err
	} else if usageKept && (force || !rolled) {
		if err := o.flushUsage(ctx, false); err != nil {
			return err
		}
		return o.term.RollupUsageDay(ctx, day, loc)
	}
	return nil
}

// retainUsage deletes the token usage hours and days the setting no longer
// keeps.
func (o *opsStats) retainUsage(ctx context.Context) {
	r := o.Retention()
	now := o.now()
	_, err := o.term.RetainUsage(ctx, now.Add(-time.Duration(r.UsageHourlyDays)*24*time.Hour).UnixMilli(),
		rollup.DayOf(now.AddDate(0, 0, -r.UsageDailyDays), o.location()))
	if ctx.Err() != nil {
		return
	}
	text := ""
	if err != nil {
		text = "token usage: " + err.Error()
		o.log.Warn("token usage retention failed", "err", err)
	}
	o.mu.Lock()
	o.last.usageRetainErr = text
	o.mu.Unlock()
}
