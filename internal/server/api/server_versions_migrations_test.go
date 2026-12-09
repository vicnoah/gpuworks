package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/distribution"
	"gpuworks.ai/gpuworks/internal/version"
)

// A release with the same highest migration as the database but without one
// below it cannot open the database either: migrations merged out of
// numbering order leave such builds (GWKS-940). The index lists every
// migration of a build, and the choice compares the database's applied
// versions with that list; a release listing only its highest is compared as
// before.
func TestAChoiceWithoutAMigrationTheDatabaseRecordsSaysItCannotOpenIt(t *testing.T) {
	savedVersion, savedDate, savedChannel := version.Version, version.BuildDate, version.Channel
	t.Cleanup(func() { version.Version, version.BuildDate, version.Channel = savedVersion, savedDate, savedChannel })
	version.Version, version.BuildDate, version.Channel = "b5137981c", "2026-10-11T00:11:18Z", "nightly"
	channel := newTestChannel(t)
	applied, err := newImageManifestRun(t).store.AppliedMigrationVersions()
	if err != nil || len(applied) < 3 {
		t.Fatalf("the test database's migrations = %v, %v", applied, err)
	}
	highest := applied[len(applied)-1]
	without := slices.Delete(slices.Clone(applied), len(applied)-2, len(applied)-1)

	head := channel.index.Server
	head.DatabaseMigration, head.DatabaseMigrations = highest, applied
	lacking := channel.index.Server
	lacking.ReleaseID, lacking.BuiltAt = "rel-0000", "2026-10-10T00:00:00Z"
	lacking.DatabaseMigration, lacking.DatabaseMigrations = highest, without
	legacy := channel.index.Server
	legacy.ReleaseID, legacy.BuiltAt = "rel-00000", "2026-10-09T00:00:00Z"
	legacy.DatabaseMigration, legacy.DatabaseMigrations = highest, nil
	channel.index.Server = head
	channel.index.PreviousServers = []distribution.ServerRelease{lacking, legacy}
	channel.sign()
	run := newUpgradeRun(t, &upgradingServer{StaticServerSettings: StaticServerSettings{Channel: "nightly"}}, channel)

	rec := run.do(http.MethodGet, "/api/v1/updates/server/versions?channel=nightly", "", "")
	var choices dto.ServerVersionChoices
	if err := json.Unmarshal(rec.Body.Bytes(), &choices); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("choices = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"downgrades_schema":true`) {
		t.Fatalf("wire has no downgrades_schema true: %s", rec.Body.String())
	}
	got := map[string]bool{}
	for _, choice := range choices.Versions {
		got[choice.Version] = choice.DowngradesSchema
	}
	want := map[string]bool{head.ReleaseID: false, "rel-0000": true, "rel-00000": false}
	if len(got) != len(want) {
		t.Fatalf("choices = %+v", choices.Versions)
	}
	for release, downgrades := range want {
		if got[release] != downgrades {
			t.Fatalf("%s downgrades_schema = %v, want %v (choices %+v)", release, got[release], downgrades, choices.Versions)
		}
	}
}
