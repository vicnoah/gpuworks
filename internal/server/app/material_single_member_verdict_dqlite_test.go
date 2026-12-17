//go:build linux && dqlite

package app_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// TestRestoredSeedAloneRecordsATrustRootVerdictAndKeepsServing: a restored
// seed serves alone, as the single-member runtime serves it, until its
// first joiner arrives. An agent override it published before the backup
// is rewritten. Its material loop records the verdict with its cause and
// publishes its own manifest again, and readyz and a business write answer
// 200 before the verdict, after it and after the publication.
//
// It documents current behaviour, pending GWKS-1160 on what a trust-root
// verdict should close in the single-member runtime: nothing there closes
// today, since that runtime installs no business write barrier and no
// closed business owner.
//
//	GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 \
//	  go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestRestoredSeedAloneRecordsATrustRootVerdictAndKeepsServing$'
func TestRestoredSeedAloneRecordsATrustRootVerdictAndKeepsServing(t *testing.T) {
	requireServedDatabaseHelper(t)
	t.Setenv("GPUWORKS_MASTER_SECRET", "")
	start, end := testenv.ReserveEnginePorts(t)
	ports := proto.PortRange{Start: start, End: end}
	seed, second, third := newServedMember(t, "seed", ports), newServedMember(t, "second", ports), newServedMember(t, "third", ports)
	seed.seed(t)
	// An agent override the operator put in place on the seed: a trust
	// root its manifest lists.
	override := filepath.Join(seed.cfg.DataDir, "dl", "tiny-agent")
	if err := os.MkdirAll(filepath.Dir(override), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(override, []byte("an agent override"), 0o600); err != nil {
		t.Fatal(err)
	}
	formServedCluster(t, seed, second, third)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	backup, err := app.BackupCluster(ctx, seed.cfg, app.ClusterBackupOptions{Dir: t.TempDir(), Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []*servedMember{third, second, seed} {
		m.stop(t)
	}
	if err := os.Rename(seed.cfg.DataDir, seed.cfg.DataDir+".before-restore"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RestoreClusterMember(ctx, app.Config{DataDir: seed.cfg.DataDir}, backup.Path, app.ClusterRestoreOptions{Timeout: 2 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(override); err != nil {
		t.Fatalf("the restore did not put the agent override back: %v", err)
	}
	seed.start(t)

	logged := func(text string) bool {
		raw, _ := os.ReadFile(seed.log)
		return strings.Contains(string(raw), text)
	}
	serving := func(when string) {
		t.Helper()
		if got := seed.ready(); got != http.StatusOK {
			t.Errorf("readyz %s: %d, want 200", when, got)
		}
		status, _, body := seed.callOnce(t, http.MethodPost, "/api/v1/apikeys", map[string]any{"name": "write " + when})
		if status != http.StatusOK && status != http.StatusCreated {
			t.Errorf("a business write %s: %d %s, want it to commit", when, status, body)
		}
	}

	// The loop's first pass after the start: the restart check, then the
	// full pass that publishes this member's own manifest.
	servedEventually(t, "the restored seed's first material pass", 3*time.Minute, func() bool {
		return logged("cluster material restart requires full replication") || logged("cluster material restart scheduling restored")
	})
	serving("before the verdict")
	if logged(`caller=material_`) {
		t.Fatalf("the restored seed closed before its trust roots changed:\n%s", grepLog(t, seed.log, "caller="))
	}

	// The agent override is rewritten, long enough ago that it is not still
	// being written.
	if err := os.WriteFile(override, []byte("a rewritten agent override"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(override, old, old); err != nil {
		t.Fatal(err)
	}
	servedEventually(t, "the verdict on the rewritten agent override", 8*time.Minute, func() bool {
		return logged("closed business admission invalidated")
	})
	serving("after the verdict")
	servedEventually(t, "the seed's publication after the verdict", 8*time.Minute, func() bool {
		return logged("cluster material republished after a verdict")
	})
	serving("after the publication")
	t.Logf("the restored seed's closes and publications:\n%s", grepLog(t, seed.log, "closed business admission", "republished after a verdict", "material outcome"))
}

// grepLog returns the lines of the log at path that contain any of texts.
func grepLog(t *testing.T, path string, texts ...string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		for _, text := range texts {
			if strings.Contains(line, text) {
				out = append(out, line)
				break
			}
		}
	}
	return strings.Join(out, "\n")
}
