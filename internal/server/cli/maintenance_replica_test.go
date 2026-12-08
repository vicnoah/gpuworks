package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/uninstallcheck"
)

// replicaDataDir is the data directory of a single member: the native
// directory of its replicated database, and no gpuworks.db.
func replicaDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "gpuworks.db.dqlite"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func onlyNativeDirectory(t *testing.T, dir string) {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name() != "gpuworks.db.dqlite" {
		var names []string
		for _, e := range list {
			names = append(names, e.Name())
		}
		t.Fatalf("the command left %v in the data directory", names)
	}
}

// A build without the cluster runtime refuses to migrate a replicated
// database: it used to create and migrate an empty gpuworks.db beside it,
// which the next start of the replicated server refuses (GWKS-604).
func TestMigrateRefusesAReplicatedDatabaseWithoutTheClusterRuntime(t *testing.T) {
	dir := replicaDataDir(t)
	err := (Options{}).migrate(discardLog(), []string{"--data", dir})
	var replicated *store.ReplicatedDatabaseError
	if !errors.As(err, &replicated) {
		t.Fatalf("migrate = %v, want *store.ReplicatedDatabaseError", err)
	}
	onlyNativeDirectory(t, dir)
}

// Extra commands open the database through the same path.
func TestEnvOpenMaintenanceStoreRefusesAReplicatedDatabaseWithoutTheClusterRuntime(t *testing.T) {
	dir := replicaDataDir(t)
	st, err := (Env{}).OpenMaintenanceStore(dir, "")
	var replicated *store.ReplicatedDatabaseError
	if !errors.As(err, &replicated) {
		if st != nil {
			st.Close()
		}
		t.Fatalf("OpenMaintenanceStore = %v, want *store.ReplicatedDatabaseError", err)
	}
	onlyNativeDirectory(t, dir)
}

// `plugin compat` on a replicated database it cannot read fails: it used to
// report "compatible", which a downgrade would have trusted.
func TestPluginCompatRefusesAReplicatedDatabaseWithoutTheClusterRuntime(t *testing.T) {
	dir := replicaDataDir(t)
	var out bytes.Buffer
	err := (Options{}).pluginCompat([]string{"--data", dir}, &out)
	var replicated *store.ReplicatedDatabaseError
	if !errors.As(err, &replicated) || strings.Contains(out.String(), "compatible") {
		t.Fatalf("compat = %v, output %q; want a refusal", err, out.String())
	}
	onlyNativeDirectory(t, dir)
}

// support-bundle keeps requiring a SQLite file and creates none beside a
// replicated database, now that reset-password resolves its own way.
func TestSupportBundleCreatesNothingBesideAReplicatedDatabase(t *testing.T) {
	dir := replicaDataDir(t)
	err := (Options{}).supportBundle(context.Background(), discardLog(), []string{"--data", dir, "--out", filepath.Join(t.TempDir(), "bundle.tar.gz")})
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("support-bundle = %v", err)
	}
	onlyNativeDirectory(t, dir)
}

// reset-password finds a replicated database by its native directory on the
// backend that serves one, and only there.
func TestResetPasswordDatabaseOnTheReplicatedBackend(t *testing.T) {
	dir := replicaDataDir(t)
	want := filepath.Join(dir, "gpuworks.db")
	if got, err := resetPasswordDatabase(dir, "", true); err != nil || got != want {
		t.Fatalf("replicated: %q, %v", got, err)
	}
	if _, err := resetPasswordDatabase(dir, "", false); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("SQLite found a replicated database: %v", err)
	}
	if _, err := resetPasswordDatabase(t.TempDir(), "", true); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("replicated found a database in an empty directory: %v", err)
	}
	onlyNativeDirectory(t, dir)
}

// The uninstall checklist names why it could not read a replicated
// database, in a code a script reads.
func TestUninstallInventoryCodesAReplicatedDatabaseWithoutTheClusterRuntime(t *testing.T) {
	dir := replicaDataDir(t)
	items := uninstallInventory(context.Background(), filepath.Join(dir, "gpuworks.db"), store.RuntimeBackend{})
	if len(items) != 1 || items[0].Status != uninstallcheck.Unknown || items[0].Code != messages.ErrorUninstallDatabaseNeedsClusterRuntime {
		t.Fatalf("items = %+v", items)
	}
	onlyNativeDirectory(t, dir)
}
