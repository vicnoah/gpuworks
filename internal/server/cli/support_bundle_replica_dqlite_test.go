//go:build linux && dqlite

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/diagnostics"
)

// singleMemberLog writes the server log a single member's collection reads.
func singleMemberLog(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	line := "time=" + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) + " level=INFO msg=\"single member log line\"\n"
	if err := os.WriteFile(filepath.Join(dir, "logs", "gpuworks-server.log"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

func bundleManifest(t *testing.T, files map[string]string) map[string]diagnostics.BundleItem {
	t.Helper()
	var b diagnostics.Bundle
	if err := json.Unmarshal([]byte(files["manifest.json"]), &b); err != nil {
		t.Fatalf("manifest.json: %v\n%s", err, files["manifest.json"])
	}
	items := map[string]diagnostics.BundleItem{}
	for _, it := range b.Items {
		items[it.Path] = it
	}
	return items
}

// support-bundle collects a stopped single member's records from its
// replicated database, the backend the build serves, and leaves no SQLite
// file beside it (GWKS-653). It used to look for gpuworks.db and fail with
// "does not exist".
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 go test -tags=dqlite,nosqlite3 ./internal/server/cli -count=1 -run '^TestSupportBundleOnASingleMember'
func TestSupportBundleOnASingleMemberReadsItsReplicatedDatabase(t *testing.T) {
	useServedBackend(t)
	dir := singleMemberData(t)
	singleMemberLog(t, dir)
	out := filepath.Join(t.TempDir(), "bundle.tar.gz")
	code, logged, printed := operatorOutput(t, "--data", dir, "--out", out)
	if code != 0 {
		t.Fatalf("exit %d, printed %q:\n%s", code, printed, logged)
	}
	noSQLiteFile(t, dir)
	files := bundleFiles(t, out)
	if !strings.Contains(files["db/settings.json"], "{") || files["db/nodes.json"] == "" {
		t.Fatalf("the replicated database's records are not in the collection: %v", keys(files))
	}
	if !strings.Contains(files["server/gpuworks-server.log"], "single member log line") {
		t.Fatal("the server log is not in the collection")
	}
	if it, ok := bundleManifest(t, files)["db"]; ok {
		t.Fatalf("the database was read, yet the manifest marks it: %+v", it)
	}
}

// While the server holds the data directory the replicated database cannot
// be opened beside it: the collection holds the files and logs, db fails
// with the reason, and the operator is told. Records only the database can
// name (--deployments, --instances) are refused rather than left out.
func TestSupportBundleOnASingleMemberBesideItsServerCollectsTheFiles(t *testing.T) {
	useServedBackend(t)
	dir := singleMemberData(t)
	singleMemberLog(t, dir)
	release, err := takeServerLock(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	out := filepath.Join(t.TempDir(), "bundle.tar.gz")
	code, logged, printed := operatorOutput(t, "--data", dir, "--out", out)
	if code != 0 {
		t.Fatalf("exit %d, printed %q:\n%s", code, printed, logged)
	}
	if !strings.Contains(printed, "support-bundle: the database "+filepath.Join(dir, "gpuworks.db")+" could not be opened (") ||
		!strings.Contains(printed, "is running; stop it first") || !strings.Contains(printed, "collecting the files and logs without its records") {
		t.Fatalf("the operator is told:\n%s", printed)
	}
	noSQLiteFile(t, dir)
	files := bundleFiles(t, out)
	if !strings.Contains(files["server/gpuworks-server.log"], "single member log line") {
		t.Fatal("the server log is not in the collection")
	}
	if it := bundleManifest(t, files)["db"]; it.Status != proto.CheckFail || !strings.Contains(it.Evidence, "is running; stop it first") {
		t.Fatalf("db item = %+v", it)
	}
	for _, flag := range [][]string{{"--deployments", "3"}, {"--instances", "abc"}} {
		code, logged := runSupportBundle(t, append([]string{"--data", dir, "--out", filepath.Join(t.TempDir(), "b.tar.gz")}, flag...)...)
		if code == 0 || !strings.Contains(logged, "read the database") {
			t.Fatalf("%v beside a running server: exit %d\n%s", flag, code, logged)
		}
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
