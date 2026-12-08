package cli

import (
	"os"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/securefile"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
)

// A replicated installation has no gpuworks.db file, only the native
// directory beside its path: the installation is still recognized by its
// data directory, so the maintenance command keeps the installation's
// permission policy instead of falling back to owner-only (docs/adr/0107
// decision 9). Another directory's gpuworks.db never borrows it.
func TestMaintenancePolicyMatchesAReplicatedInstallationByDataDirectory(t *testing.T) {
	layout := selfinstall.NewLayout(t.TempDir(), t.TempDir(), "")
	if err := os.Mkdir(filepath.Join(layout.DataDir, "gpuworks.db.dqlite"), 0o700); err != nil {
		t.Fatal(err)
	}
	trusted, err := securefile.TrustedGroup(os.Getgid())
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(selfinstall.Layout) (securefile.Policy, error) { return trusted, nil }
	policy, matched, err := maintenancePolicyForDatabase(filepath.Join(layout.DataDir, "gpuworks.db"), layout, resolve)
	if err != nil || !matched || policy != trusted {
		t.Fatalf("replicated installation not matched: policy=%v matched=%v err=%v", policy, matched, err)
	}
	other := filepath.Join(t.TempDir(), "gpuworks.db")
	if _, matched, err := maintenancePolicyForDatabase(other, layout, resolve); err != nil || matched {
		t.Fatalf("another directory borrowed the installation's policy: matched=%v err=%v", matched, err)
	}
	if _, matched, err := maintenancePolicyForDatabase(filepath.Join(layout.DataDir, "other.db"), layout, resolve); err != nil || matched {
		t.Fatalf("another file in the data directory borrowed the installation's policy: matched=%v err=%v", matched, err)
	}
}
