package app

import (
	"context"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/server/traceexport"
)

// settingFollowEvery is how often a member re-reads a replicated setting it
// holds a copy of in memory and applies it when it changed: the data
// retention (opsStats) and the telemetry export (telemetryService). A write
// updates the copy of the process that made it at once; the other members of
// a control plane cluster have no signal of it (the event bus is
// process-local), so they act on it this late at most. Each read is one row.
const settingFollowEvery = 5 * time.Second

// followRetention re-reads the setting and applies it when it is not the one
// in effect, which is how an edit made through another member of a control
// plane cluster reaches this member: the loop calls it every followEvery, the
// settings page on every read. A read that fails keeps the retention in
// effect; a missing or broken setting is the configuration's, as at start.
func (o *opsStats) followRetention() {
	read := o.retention.Load()
	r, err := o.store.LoadDataRetention(o.fallback)
	if err != nil {
		if !o.followFailing.Swap(true) {
			o.log.Warn("data retention setting not read; the one in effect stays", "err", err)
		}
		return
	}
	o.followFailing.Store(false)
	o.applyMu.Lock()
	defer o.applyMu.Unlock()
	// A save through this member since the read is newer than what was read.
	if o.retention.Load() == read && r != *read {
		o.apply(r)
	}
}

// apply puts r in effect and asks for a retention pass by it; the caller
// holds applyMu.
func (o *opsStats) apply(r store.DataRetention) {
	o.retention.Store(&r)
	o.applyRequestLogLimits(r)
	for _, kick := range o.retentionKicks() {
		select {
		case kick <- struct{}{}:
		default:
		}
	}
}

// retentionKicks are the loops that retain by the setting and run a pass
// when it changes: this member's stats.db maintenance and the leader's token
// usage retention (runUsageMaintenance).
func (o *opsStats) retentionKicks() []chan struct{} { return []chan struct{}{o.kick, o.usageKick} }

// run applies the stored setting every followEvery until ctx ends.
func (t *telemetryService) run(ctx context.Context) {
	tick := time.NewTicker(t.followEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			t.follow(false)
		}
	}
}

// follow configures the exporter from the stored setting when it differs from
// the value last applied (always when first). A setting that does not decrypt
// or validate turns export off and is reported, as at start; a read that
// fails leaves the exporter as it is and is reported until a read succeeds.
func (t *telemetryService) follow(first bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	raw, err := t.store.LookupSetting(store.SettingTelemetryExport)
	if err != nil {
		t.settingErr = "read telemetry export setting: " + err.Error()
		return
	}
	if !first && raw == t.applied && t.settingErr == "" {
		return
	}
	stored, err := t.store.DecodeTelemetryExport(raw)
	if err == nil {
		err = t.exporter.Configure(exportConfig(stored))
	}
	t.applied, t.settingErr = raw, ""
	if err != nil {
		_ = t.exporter.Configure(traceexport.Config{})
		t.settingErr = err.Error()
	}
}
