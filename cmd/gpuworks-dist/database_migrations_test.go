package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/distribution"
)

// The index carries every core migration of the build, read from the
// build's `gpuworks database-migrations`, so a console can tell a release
// without a migration below its highest (GWKS-940); the signed index a
// console reads has the list.
func TestAssembleListsEveryCoreMigration(t *testing.T) {
	dist := distDir(t, "gpuworks-abc123-linux-amd64.tar.gz", "SHA256SUMS")
	in := realInput(t, dist)
	in.DatabaseMigration = 266
	in.DatabaseMigrations = `{"core":{"versions":[1,2,264,266],"digest":"0123"},"extensions":{"quota":{"versions":[1],"digest":"4567"}}}` + "\n"
	index, err := assemble(in)
	if err != nil {
		t.Fatal(err)
	}
	if index.Server.DatabaseMigration != 266 || !slices.Equal(index.Server.DatabaseMigrations, []int{1, 2, 264, 266}) {
		t.Fatalf("server = %d %v", index.Server.DatabaseMigration, index.Server.DatabaseMigrations)
	}
	payload, _, err := distribution.Open(readTree(t, in.OutDir, "nightly/index.json"), distribution.Keys{"test": testPublic})
	if err != nil {
		t.Fatal(err)
	}
	var signed struct {
		Server map[string]json.RawMessage `json:"server"`
	}
	if err := json.Unmarshal(payload, &signed); err != nil || string(signed.Server["database_migration"]) != "266" ||
		strings.Join(strings.Fields(string(signed.Server["database_migrations"])), "") != "[1,2,264,266]" {
		t.Fatalf("signed index server = %s, %v", payload, err)
	}
	parsed, err := distribution.ParseIndex(payload, "nightly")
	if err != nil || !parsed.Server.DowngradesSchema([]int{1, 2, 265, 266}) || parsed.Server.DowngradesSchema([]int{1, 2, 266}) {
		t.Fatalf("parsed = %+v, %v", parsed.Server, err)
	}
}

func TestCoreMigrationVersionsRefusesWhatABuildDoesNotPrint(t *testing.T) {
	if versions, err := coreMigrationVersions("  \n"); err != nil || versions != nil {
		t.Fatalf("no output = %v, %v; want no list", versions, err)
	}
	for name, output := range map[string]string{
		"not json":         "266",
		"no core versions": `{"core":{"versions":[],"digest":"00"}}`,
		"not ascending":    `{"core":{"versions":[1,3,2],"digest":"00"}}`,
		"a version twice":  `{"core":{"versions":[1,2,2],"digest":"00"}}`,
	} {
		if versions, err := coreMigrationVersions(output); err == nil {
			t.Errorf("%s: versions = %v, want an error", name, versions)
		}
	}
}
