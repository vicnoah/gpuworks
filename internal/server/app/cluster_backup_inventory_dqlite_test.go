//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/testport"
)

// GWKS-750: a member that lacks a file its database names writes no
// archive. The backup runs the material inventory a restore runs and refuses
// with a code that names every missing file, instead of writing an archive
// that inspect passes and only the restore refuses. Once the files are back,
// the same member backs up.
func TestClusterBackupRefusesAMemberMissingAReferencedFile(t *testing.T) {
	cfg, enrollmentAddress := enrollmentNativeConfig(t)
	if err := os.Chmod(cfg.DataDir, 0750); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()
	if _, err := InitializeEnrollment(ctx, cfg, enrollmentAddress, "https://"+enrollmentAddress); err != nil {
		t.Fatal(err)
	}
	if _, err := ActivateDatabaseAddress(ctx, cfg, testport.Address(t)); err != nil {
		t.Fatal(err)
	}
	running, err := store.OpenRuntime(ctx, filepath.Join(cfg.DataDir, "gpuworks.db"), bus.New(), store.ReplicatedBackend())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = running.Close() }()
	seedEveryMaterial(t, cfg.DataDir, running)
	moved := map[string]string{}
	for _, name := range []string{"images/offline.tar", "model-logos/logo.png"} {
		from := filepath.Join(cfg.DataDir, filepath.FromSlash(name))
		to := filepath.Join(t.TempDir(), filepath.Base(name))
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
		moved[from] = to
	}
	// The logo is a reference this member may not have received yet (ADR
	// 0095): the inventory, and so the restore, lets it be pending.
	dir := t.TempDir()
	_, err = BackupCluster(ctx, cfg, ClusterBackupOptions{Dir: dir, Timeout: 60 * time.Second})
	var product *messages.ProductError
	if !errors.As(err, &product) || product.Code() != messages.ErrorClusterBackupMaterialMissing {
		t.Fatalf("backup of a member missing its offline image = %v, want %s", err, messages.ErrorClusterBackupMaterialMissing)
	}
	if got := product.Params(); got["paths"] != "images/offline.tar" || got["count"] != 1 {
		t.Fatalf("refused backup names %v, want the offline image alone", got)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("a refused backup left %v in its directory (%v)", left, err)
	}
	for from, to := range moved {
		if err := os.Rename(to, from); err != nil {
			t.Fatal(err)
		}
	}
	backup, err := BackupCluster(ctx, cfg, ClusterBackupOptions{Dir: dir, Timeout: 60 * time.Second})
	if err != nil {
		t.Fatalf("backup once the files are back: %v", err)
	}
	if _, err := InspectClusterBackup(backup.Path); err != nil {
		t.Fatal(err)
	}
}

// A file removed after the inventory and before the copy is left out of the
// archive by its writer; the backup removes that archive and refuses with the
// same code, naming the file.
func TestClusterBackupRemovesAnArchiveThatLostARequiredFile(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "cluster-backup.tar")
	if err := os.WriteFile(dest, []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	written := ClusterBackupManifest{Files: []ClusterBackupFile{{Name: "data/model-logos/logo.png"}}}
	required := []string{"data/images/offline.tar", "data/model-logos/logo.png"}
	err := clusterBackupHoldsRequired(dest, written, required)
	var product *messages.ProductError
	if !errors.As(err, &product) || product.Code() != messages.ErrorClusterBackupMaterialMissing || product.Params()["paths"] != "images/offline.tar" {
		t.Fatalf("archive without a required file = %v, want %s naming images/offline.tar", err, messages.ErrorClusterBackupMaterialMissing)
	}
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the archive that lost a required file was kept: %v", err)
	}
	if err := clusterBackupHoldsRequired(dest, ClusterBackupManifest{Files: []ClusterBackupFile{{Name: "data/images/offline.tar"}}}, required[:1]); err != nil {
		t.Fatalf("complete archive refused: %v", err)
	}
}

// Only the first names fit in the code's parameter; the count is complete.
func TestClusterBackupMissingNamesAreBounded(t *testing.T) {
	var files []MaterialFile
	for i := range materialsMissingNamed + 3 {
		files = append(files, MaterialFile{Class: MaterialBenchmarkDetail, Path: fmt.Sprintf("benchmark-artifacts/d%02d", i)})
	}
	missing := &materialsMissingError{files: files}
	var product *messages.ProductError
	if !errors.As(clusterBackupMaterialMissing(missing, missing), &product) {
		t.Fatal("not a product error")
	}
	paths, _ := product.Params()["paths"].(string)
	if product.Params()["count"] != materialsMissingNamed+3 || !strings.HasSuffix(paths, "(+3)") || strings.Count(paths, ",") != materialsMissingNamed-1 {
		t.Fatalf("params = %v", product.Params())
	}
	if !strings.HasSuffix(missing.Error(), "and 3 more") {
		t.Fatalf("error = %q", missing.Error())
	}
}
