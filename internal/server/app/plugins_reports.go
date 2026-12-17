package app

import (
	"context"
	"fmt"
	"io"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/pluginbridge"
	"gpuworks.ai/gpuworks/internal/server/pluginhost"
	"gpuworks.ai/gpuworks/internal/server/pushstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// The plugin administration's lifecycle calls and reports, converted from
// the bridge's types to the API's.

func (p pluginAdmin) Restart(ctx context.Context, id, by string) (dto.Plugin, error) {
	v, err := p.b.Restart(ctx, id, by)
	return pluginDTO(v), productErrorOf(err)
}

func (p pluginAdmin) Upgrade(ctx context.Context, id string, body io.Reader, approve, by string) (dto.PluginUpgraded, error) {
	up, err := p.b.Upgrade(ctx, id, body, pluginbridge.UpgradeRequest{Approve: extapi.Digest(approve), By: by})
	if err != nil {
		return dto.PluginUpgraded{}, productErrorOf(err)
	}
	return dto.PluginUpgraded{Plugin: pluginDTO(up.View), Previous: up.Previous, AutoApproved: up.AutoApproved, Unchanged: up.Unchanged}, nil
}

func (p pluginAdmin) Rollback(ctx context.Context, id string, restoreState bool, by string) (dto.Plugin, error) {
	v, err := p.b.Rollback(ctx, id, pluginbridge.RollbackRequest{RestoreState: restoreState, By: by})
	return pluginDTO(v), productErrorOf(err)
}

func (p pluginAdmin) Uninstall(ctx context.Context, id string, purge bool, confirm, by string) (dto.PluginImpact, error) {
	im, err := p.b.Uninstall(ctx, id, pluginbridge.UninstallRequest{Purge: purge, Confirm: extapi.Digest(confirm), By: by})
	return pluginImpactDTO(im), productErrorOf(err)
}

func (p pluginAdmin) Impact(_ context.Context, id string) (dto.PluginImpact, error) {
	im, err := p.b.Impact(id)
	if err != nil {
		return dto.PluginImpact{}, productErrorOf(err)
	}
	return pluginImpactDTO(im), nil
}

func pluginImpactDTO(im pushstate.Impact) dto.PluginImpact {
	out := dto.PluginImpact{ID: im.Owner, Version: im.Version, Confirm: string(im.Digest), Tables: make([]dto.PluginImpactTable, len(im.Tables)),
		Nodes: emptyIfNil(im.Nodes), Features: nonNil(im.Features), Caps: nonNil(im.Caps), Banners: im.Banners, Overrides: emptyIfNil(im.Overrides),
		UsersAffected: im.UsersAffected}
	for i, t := range im.Tables {
		out.Tables[i] = dto.PluginImpactTable{Kind: t.Kind, Entries: t.Entries}
	}
	return out
}

func (p pluginAdmin) State(_ context.Context, id string) (dto.PluginState, error) {
	r, err := p.b.Report(id)
	if err != nil {
		return dto.PluginState{}, productErrorOf(err)
	}
	out := dto.PluginState{ID: r.Owner, Installed: r.Installed, Verified: r.Verified, Now: r.Now.UTC(), GraceS: int64(r.Grace.Seconds()),
		Tables: make([]dto.PluginStateTable, len(r.Tables)), Overrides: make([]dto.PluginOverride, len(r.Overrides))}
	if !r.DownSince.IsZero() {
		since, clamp := r.DownSince.UTC(), r.ClampAt.UTC()
		out.DownSince, out.ClampAt = &since, &clamp
	}
	for i, t := range r.Tables {
		out.Tables[i] = dto.PluginStateTable{Kind: t.Kind, Schema: t.Schema, Generation: t.Generation, Digest: string(t.Digest), Entries: t.Entries,
			PushedAt: t.PushedAt.UTC()}
		if !t.NextStep.IsZero() {
			next := t.NextStep.UTC()
			out.Tables[i].NextStep = &next
		}
	}
	for i, o := range r.Overrides {
		out.Overrides[i] = pluginOverrideDTO(o)
	}
	return out, nil
}

func (p pluginAdmin) Catalog(context.Context) (dto.PluginCatalog, error) {
	c, err := p.b.Catalog()
	if err != nil {
		return dto.PluginCatalog{}, productErrorOf(err)
	}
	out := dto.PluginCatalog{Items: make([]dto.PluginCatalogEntry, len(c.Entries)), Errors: make([]dto.PluginCatalogError, len(c.Errors))}
	for i, e := range c.Entries {
		out.Items[i] = pluginCatalogEntryDTO(e)
	}
	for i, x := range c.Errors {
		out.Errors[i] = dto.PluginCatalogError{Publisher: x.Publisher, Message: dto.ProductMessage{Code: x.Code, Params: x.Params, Message: x.Message}}
	}
	return out, nil
}

// pluginCatalogEntryDTO is e on the wire; its reason is why this server
// installs nothing (e.Unavailable) or, failing that, the refusal of the
// newest build refused when nothing newer is installable.
func pluginCatalogEntryDTO(e pluginbridge.CatalogEntry) dto.PluginCatalogEntry {
	item := dto.PluginCatalogEntry{ID: e.ID, Publisher: e.Publisher, Installed: e.Installed, Installable: e.Installable,
		Refused: make([]dto.PluginCatalogRefusal, len(e.Refused))}
	if e.Best != nil {
		item.BestVersion, item.MinCoreHint = e.Best.Version, e.Best.MinCoreHint
	}
	for j, r := range e.Refused {
		item.Refused[j] = dto.PluginCatalogRefusal{Version: r.Version, MinCoreHint: r.MinCoreHint,
			Message: dto.ProductMessage{Code: r.Code, Params: r.Params, Message: r.Message}}
	}
	switch {
	case e.Unavailable != nil:
		item.Reason = &dto.ProductMessage{Code: e.Unavailable.Code, Params: e.Unavailable.Params, Message: e.Unavailable.Message}
	case !e.Installable && len(e.Refused) > 0:
		first := item.Refused[0].Message
		item.Reason = &first
	}
	return item
}

func (p pluginAdmin) Logs(_ context.Context, id string, from api.PluginLogCursor) (api.PluginLogs, <-chan struct{}, error) {
	logs, changed, err := p.b.Logs(id, pluginhost.LogCursor{Event: from.Event, Stderr: from.Stderr})
	if err != nil {
		return api.PluginLogs{}, nil, productErrorOf(err)
	}
	out := api.PluginLogs{Events: make([]dto.PluginEvent, len(logs.Events)), EventsTruncated: logs.EventsTruncated, Stderr: logs.Stderr,
		StderrFrom: logs.StderrFrom, StderrTruncated: logs.StderrTruncated, Next: api.PluginLogCursor{Event: logs.Next.Event, Stderr: logs.Next.Stderr}}
	for i, e := range logs.Events {
		out.Events[i] = pluginEventDTO(id, e)
	}
	return out, changed, nil
}

// pluginEventDTO is one supervision event; a coded one carries an English
// fallback naming the state, as every product message does.
func pluginEventDTO(id string, e pluginhost.Event) dto.PluginEvent {
	out := dto.PluginEvent{Seq: e.Seq, At: e.At.UTC(), State: string(e.State)}
	if e.Code != "" {
		out.Message = &dto.ProductMessage{Code: e.Code, Params: e.Params, Message: fmt.Sprintf("plugin %s is %s", id, e.State)}
	}
	return out
}

// emptyIfNil is l, or an empty list for nil, so the wire shows [].
func emptyIfNil[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}
