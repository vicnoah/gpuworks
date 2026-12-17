package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/distribution"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/version"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestAChoiceTheDataIsTooNewForSaysSo ./internal/server/api/

// A release the server's data refuses (ServerSettings.ReleaseRefusedByData,
// ADR 0094 decision 7.4) is listed with the reason "data" and cannot be
// chosen, whether the refusal is SERVER_RELEASE_TOO_OLD_FOR_DATA or markers
// that could not be read; the server is asked with each release's build
// time, which decides a nightly. When it refuses nothing every release can
// be chosen. Which releases the markers refuse is the server's own test
// (TestSelfUpgradeRefusesAReleaseTooOldForTheData in app).
func TestAChoiceTheDataIsTooNewForSaysSo(t *testing.T) {
	savedVersion, savedDate, savedChannel := version.Version, version.BuildDate, version.Channel
	t.Cleanup(func() { version.Version, version.BuildDate, version.Channel = savedVersion, savedDate, savedChannel })
	// An unpublished nightly built after the channel's head lists every
	// release, so the reasons are the only difference between the cases.
	version.Version, version.BuildDate, version.Channel = "b5137981c", "2026-12-09T00:00:00Z", "nightly"
	channel := newTestChannel(t)
	head := channel.index.Server
	head.ReleaseID, head.BuiltAt = "rel-0003", "2026-12-08T00:00:00Z"
	beforeFloor := head
	beforeFloor.ReleaseID, beforeFloor.BuiltAt = "rel-0002", "2026-11-20T00:00:00Z"
	oldRelease := head
	oldRelease.ReleaseID, oldRelease.BuiltAt = "v26.11.4", "2026-12-02T00:00:00Z"
	channel.index.Server, channel.index.PreviousServers = head, []distribution.ServerRelease{oldRelease, beforeFloor}
	channel.sign()

	reasons := func(run *imageManifestRun) string {
		t.Helper()
		rec := run.do(http.MethodGet, "/api/v1/updates/server/versions?channel=nightly", "", "")
		var choices dto.ServerVersionChoices
		if err := json.Unmarshal(rec.Body.Bytes(), &choices); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("choices = %d %s", rec.Code, rec.Body.String())
		}
		var out []string
		for _, c := range choices.Versions {
			out = append(out, c.Version+":"+c.Reason)
		}
		return strings.Join(out, " ")
	}
	allows := &upgradingServer{StaticServerSettings: StaticServerSettings{Channel: "nightly"}}
	if got := reasons(newUpgradeRun(t, allows, channel)); got != "rel-0003: v26.11.4: rel-0002:" {
		t.Fatalf("choices when the data refuses nothing = %s", got)
	}

	tooOld := messages.NewProductError(messages.ErrorServerReleaseTooOldForData, "too old", nil)
	refuses := &upgradingServer{StaticServerSettings: StaticServerSettings{Channel: "nightly"},
		refuseData: map[string]error{"v26.11.4": tooOld, "rel-0002": errors.New("database is locked")}}
	run := newUpgradeRun(t, refuses, channel)
	if got := reasons(run); got != "rel-0003: v26.11.4:data rel-0002:data" {
		t.Fatalf("choices when the data refuses two releases = %s", got)
	}
	if !slices.Contains(refuses.asked, "rel-0002@2026-11-20T00:00:00Z") {
		t.Fatalf("asked %v, want each release with its build time", refuses.asked)
	}
	rec := run.do(http.MethodGet, "/api/v1/updates/server/versions?channel=nightly", "", "")
	if !strings.Contains(rec.Body.String(), `"version":"v26.11.4"`) || !strings.Contains(rec.Body.String(), `"reason":"data"`) {
		t.Fatalf("wire = %s", rec.Body.String())
	}
}
