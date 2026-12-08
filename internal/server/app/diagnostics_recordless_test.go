package app

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/diagnostics"
)

// A collection made without the server whose main database could not be
// opened (a replicated database beside its running server, GWKS-653) holds
// the files and logs; db fails with why, and no database file is created.
func TestAnOfflineCollectionWithoutTheDatabaseKeepsTheFiles(t *testing.T) {
	data := t.TempDir()
	logFile := filepath.Join(data, "logs", "gpuworks-server.log")
	if err := os.MkdirAll(filepath.Dir(logFile), 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(logFile, []byte("time="+at+" level=INFO msg=\"before the collection\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	why := errors.New("the server (pid 42) is running; stop it first")
	bundle, archive, err := CollectDiagnosticsOffline(t.Context(), OfflineDiagnosticsRequest{DataDir: data, DBPath: filepath.Join(data, "gpuworks.db"), RecordsUnread: why,
		LogFile: logFile, WorkDir: t.TempDir(), Request: diagnostics.BundleRequest{RequestedBy: "support-bundle", From: time.Now().Add(-time.Hour), To: time.Now()}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil || bundle.State != "ready" || archive == "" {
		t.Fatalf("collection = %q, %q, %v", bundle.State, archive, err)
	}
	items := map[string]diagnostics.BundleItem{}
	for _, it := range bundle.Items {
		items[it.Path] = it
	}
	if it := items["db"]; it.Status != proto.CheckFail || it.Evidence != why.Error() {
		t.Fatalf("db item = %+v", it)
	}
	if it := items["server/gpuworks-server.log"]; it.Status != proto.CheckPass || it.Bytes == 0 {
		t.Fatalf("log item = %+v", it)
	}
	for path := range items {
		if strings.HasPrefix(path, "db/") {
			t.Fatalf("a collection without the database has %s", path)
		}
	}
	if _, err := os.Lstat(filepath.Join(data, "gpuworks.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the collection created a database: %v", err)
	}
}

// Nothing to read and no reason why is the caller's mistake, not an empty
// collection.
func TestAnOfflineCollectionNeedsTheDatabaseOrWhyNot(t *testing.T) {
	_, _, err := CollectDiagnosticsOffline(t.Context(), OfflineDiagnosticsRequest{DataDir: t.TempDir(), WorkDir: t.TempDir()}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil {
		t.Fatal("a collection with neither the database nor why it is missing")
	}
}
