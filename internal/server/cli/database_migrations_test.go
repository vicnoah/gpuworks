package cli

import (
	"encoding/json"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// A cluster upgrade asks the installed and the new server which migrations
// they have, as one line of JSON; database-migration keeps printing the
// highest version only, which earlier upgrade commands read as a number.
func TestRunPrintsTheBuildsMigrations(t *testing.T) {
	run := func(command string) (int, string) {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = w
		code := Run(discardLog(), []string{command}, io.Discard, Options{})
		os.Stdout = stdout
		_ = w.Close()
		out, _ := io.ReadAll(r)
		return code, string(out)
	}
	code, out := run(databaseMigrationsCommand)
	if code != 0 || strings.Count(out, "\n") != 1 {
		t.Fatalf("exit %d, output %q", code, out)
	}
	var inventory store.SchemaInventory
	if err := json.Unmarshal([]byte(out), &inventory); err != nil {
		t.Fatal(err)
	}
	want := store.SchemaInventoryOf(nil)
	if !slices.Equal(inventory.Core.Versions, want.Core.Versions) || inventory.Core.Digest != want.Core.Digest || inventory.Extensions != nil {
		t.Fatalf("inventory = %+v", inventory)
	}
	code, out = run("database-migration")
	if code != 0 || strings.TrimSpace(out) != strconv.Itoa(slices.Max(inventory.Core.Versions)) {
		t.Fatalf("database-migration: exit %d, output %q", code, out)
	}
}
