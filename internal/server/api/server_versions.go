package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/distribution"
	"gpuworks.ai/gpuworks/internal/version"
)

// Older clients post no selection (an empty body or object) to install the
// channel head. Once any field is supplied, the channel and version are required.
func readUpgradeSelection(body io.Reader) (dto.ServerUpgradeSelection, bool) {
	var fields map[string]string
	reader := json.NewDecoder(body)
	err := reader.Decode(&fields)
	if err == io.EOF {
		return dto.ServerUpgradeSelection{}, true
	}
	if err != nil || reader.Decode(&struct{}{}) != io.EOF {
		return dto.ServerUpgradeSelection{}, false
	}
	if len(fields) == 0 {
		return dto.ServerUpgradeSelection{}, true
	}
	for name := range fields {
		switch name {
		case "channel", "version", "sha256", "attempt":
		default:
			return dto.ServerUpgradeSelection{}, false
		}
	}
	target := dto.ServerUpgradeSelection{Channel: fields["channel"], Version: fields["version"], SHA256: fields["sha256"], Attempt: fields["attempt"]}
	return target, distribution.KnownChannel(target.Channel) && target.Version != "" && len(target.Attempt) <= 64
}

func (a *apiHandlers) matchChannel(w http.ResponseWriter, channel string) bool {
	if channel == a.channelName() {
		return true
	}
	writeProductError(w, http.StatusConflict, ErrorUpgradeSelectionChanged, "the update channel changed; check again", nil)
	return false
}

func (a *apiHandlers) serverVersionChoices(w http.ResponseWriter, r *http.Request) {
	if !a.requireChannel(w) {
		return
	}
	channel := r.URL.Query().Get("channel")
	if !a.matchChannel(w, channel) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), updatesTimeout)
	defer cancel()
	result := dto.ServerVersionChoices{Channel: channel, Platform: runtime.GOOS + "/" + runtime.GOARCH, Versions: []dto.ServerVersionChoice{}}
	fetched, err := a.d.Outside.channel().FetchIndex(ctx, channel)
	if err != nil {
		var sourceErr *distribution.SourcesError
		if errors.As(err, &sourceErr) && sourceErr.Reason() == distribution.ReasonUnpublished {
			writeJSON(w, http.StatusOK, result)
			return
		}
		writeProductError(w, http.StatusBadGateway, ErrorUpdateSourcesUnavailable, err.Error(), map[string]any{"detail": err.Error()})
		return
	}
	if !a.matchChannel(w, channel) {
		return
	}
	// A build the channel never published has no order against its releases,
	// so all of them can be chosen. Its database may then be newer than a
	// release's schema, which the choice says (downgrades_schema): the
	// schema is not an install requirement, but a release that cannot open
	// the database refuses to start and the upgrade rolls back. A release
	// downgrades it when it lacks a migration the database records,
	// including one below its highest (distribution.ServerRelease).
	unpublished := fetched.Index.Unpublished(version.Channel, version.Version, version.BuildDate)
	applied, _ := a.d.Store.AppliedMigrationVersions()
	// A release the data is too new for is listed but cannot be chosen; the
	// server answers as its upgrade would (ServerSettings.ReleaseRefusedByData),
	// so markers that cannot be read hold back every release below the floor.
	settings := a.serverSettings()
	for index, release := range fetched.Index.Servers() {
		installed := release.ReleaseID == version.Version
		if !installed && !unpublished && !release.NewerThan(version.Version, version.BuildDate) {
			continue
		}
		choice := dto.ServerVersionChoice{Version: release.ReleaseID, Commit: release.Commit, BuiltAt: release.BuiltAt, Latest: index == 0,
			DowngradesSchema: release.DowngradesSchema(applied)}
		asset, err := release.Asset(runtime.GOOS, runtime.GOARCH)
		switch {
		case installed:
			choice.Reason = "installed"
		case settings.ReleaseRefusedByData(release.ReleaseID, release.BuiltAt) != nil:
			choice.Reason = "data"
		case err != nil:
			choice.Reason = "arch"
		default:
			choice.SHA256 = asset.SHA256
		}
		result.Versions = append(result.Versions, choice)
	}
	writeJSON(w, http.StatusOK, result)
}

func writeUpgradeBusy(w http.ResponseWriter) {
	writeProductError(w, http.StatusConflict, ErrorUpgradeInProgress, "an upgrade is in progress; check its result", nil)
}

func (a *apiHandlers) lockServerUpgrade(w http.ResponseWriter) bool {
	if a.serverUpgradeMu.TryLock() {
		if a.currentUpgradeProgress().Phase != "restart" {
			return true
		}
		a.serverUpgradeMu.Unlock()
	}
	writeUpgradeBusy(w)
	return false
}

func (a *apiHandlers) currentUpgradeProgress() dto.ServerUpgradeProgress {
	a.progressMu.Lock()
	defer a.progressMu.Unlock()
	return a.upgradeProgress
}

func (a *apiHandlers) setUpgradeProgress(p dto.ServerUpgradeProgress) {
	a.progressMu.Lock()
	defer a.progressMu.Unlock()
	a.upgradeProgress = p
}

func (a *apiHandlers) serverUpgradeResult(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("attempt")
	p := a.currentUpgradeProgress()
	if id != "" && p.Attempt == id {
		writeJSON(w, http.StatusOK, p)
		return
	}
	result, err := a.serverSettings().RollbackResult(id, r.URL.Query().Get("backup"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
