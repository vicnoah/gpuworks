package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/extpkg/layout"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// installPluginLayout gives dataDir an installed package id at version, as
// the plugins directory records one (layout.Dir.Current).
func installPluginLayout(t *testing.T, dataDir, id, version string) {
	t.Helper()
	dir := layout.New(dataDir).Version(id, version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(dir), "current"), []byte(version+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A data directory without plugins, or with only a package that was
// uninstalled (no current version), passes; one with plugins installed is
// CLUSTER_PLUGINS_INSTALLED naming them, sorted.
func TestRefuseInstalledPluginsNamesThem(t *testing.T) {
	dir := t.TempDir()
	if err := refuseInstalledPlugins(dir); err != nil {
		t.Fatalf("no plugins directory = %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, layout.DirName, "acme_gone", "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := refuseInstalledPlugins(dir); err != nil {
		t.Fatalf("only an uninstalled package's data = %v", err)
	}
	installPluginLayout(t, dir, "acme_vault", "1.0.0")
	installPluginLayout(t, dir, "acme_backup", "2.0.0")
	err := refuseInstalledPlugins(dir)
	var pe *messages.ProductError
	if !errors.As(err, &pe) || pe.Code() != messages.ErrorClusterPluginsInstalled || pe.Params()["plugins"] != "acme_backup,acme_vault" {
		t.Fatalf("installed plugins = %v", err)
	}
}
