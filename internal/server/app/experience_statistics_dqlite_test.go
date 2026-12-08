//go:build linux && dqlite

package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// On a build with the cluster runtime the experience environment's server
// starts on an empty data directory as a single-member replica, with the
// statistics start it was handed, and no SQLite file beside it (GWKS-654).
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestTheExperienceServerStartsOnTheReplicatedBackend$'
func TestTheExperienceServerStartsOnTheReplicatedBackend(t *testing.T) {
	dir := t.TempDir()
	since := time.Now().Add(-31 * 24 * time.Hour).Truncate(time.Millisecond)
	if got := experienceApp(t, dir, since); !got.Equal(since) {
		t.Fatalf("live statistics since %v, want %v", got, since)
	}
	if _, err := os.Lstat(filepath.Join(dir, "gpuworks.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a SQLite file is beside the replicated database: %v", err)
	}
	if info, err := os.Lstat(filepath.Join(dir, "gpuworks.db.dqlite")); err != nil || !info.IsDir() {
		t.Fatalf("no replicated database: %v", err)
	}
}
