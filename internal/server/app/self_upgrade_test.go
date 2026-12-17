package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/server/serverconfig"
	"gpuworks.ai/gpuworks/internal/version"
)

// installedTree lays out an installation the way `gpuworks install` does and
// returns server settings running from it.
func installedTree(t *testing.T) (*serverSettings, string, *int) {
	t.Helper()
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(dir, "gpuworks"):       "#!/bin/sh\necho 'gpuworks v1.0.0 (old, 2026-01-01)'\n",
		filepath.Join(dataDir, "master.key"): "key",
		serverconfig.Path(dir):               "listen:\n  console: [\"127.0.0.1:8800\"]\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	restarts := 0
	settings := newServerSettings(Config{ConfigPath: serverconfig.Path(dir), DataDir: dataDir}, func() { restarts++ },
		func(dest string) error { return os.WriteFile(dest, []byte("live database"), 0o600) })
	settings.executablePath = filepath.Join(dir, "gpuworks")
	return settings, dir, &restarts
}

// releaseArchive is a release archive whose binary reports releaseID and, as
// every release since console upgrades does, the console upgrade protocol.
func releaseArchive(t *testing.T, releaseID string) []byte {
	t.Helper()
	return releaseArchiveWith(t, releaseID, `  `+selfinstall.ConsoleUpgradeProtocolCommand+`) echo 1 ;;`+"\n")
}

// legacyReleaseArchive is a release from before console upgrades: it rejects
// the protocol subcommand like any subcommand it does not know.
func legacyReleaseArchive(t *testing.T, releaseID string) []byte {
	t.Helper()
	return releaseArchiveWith(t, releaseID, "")
}

func releaseArchiveWith(t *testing.T, releaseID, extraCases string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	script := []byte("#!/bin/sh\ncase \"$1\" in\n  version) echo 'gpuworks " + releaseID + " (c0ffee, 2026-10-11)' ;;\n" + extraCases +
		"  *) echo \"unknown subcommand \\\"$1\\\"\" >&2; exit 2 ;;\nesac\n")
	if err := tw.WriteHeader(&tar.Header{Name: "gpuworks-" + releaseID + "-linux-amd64/gpuworks", Mode: 0o755, Size: int64(len(script))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(script); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSelfUpgradeBlockers(t *testing.T) {
	settings, dir, _ := installedTree(t)
	if got := settings.SelfUpgradeBlocker(); got != "" {
		t.Fatalf("an installed, supervised server: blocker = %q", got)
	}
	noManager := newServerSettings(settings.cfg, nil, settings.snapshot)
	noManager.executablePath = settings.executablePath
	if got := noManager.SelfUpgradeBlocker(); got != "no_service_manager" {
		t.Fatalf("blocker = %q", got)
	}
	// The page names the installation in the command it offers instead.
	if got := noManager.InstallDir(); got != dir {
		t.Fatalf("install dir = %q, want %q", got, dir)
	}
	noConfigCfg := settings.cfg
	noConfigCfg.ConfigPath = ""
	noConfig := newServerSettings(noConfigCfg, settings.restart, settings.snapshot)
	if got := noConfig.SelfUpgradeBlocker(); got != "not_installed" {
		t.Fatalf("blocker = %q", got)
	}
	if got := noConfig.InstallDir(); got != "" {
		t.Fatalf("install dir without server.yaml = %q", got)
	}
	elsewhere := newServerSettings(settings.cfg, settings.restart, settings.snapshot)
	elsewhere.executablePath = filepath.Join(t.TempDir(), "gpuworks")
	if got := elsewhere.SelfUpgradeBlocker(); got != "not_installed_binary" {
		t.Fatalf("blocker = %q", got)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		if got := settings.SelfUpgradeBlocker(); got != "not_writable" {
			t.Fatalf("blocker = %q", got)
		}
	}
}

// A server installed straight into the agent's shared root is refused as
// shared_root before the write probe, writable or not (an older installer
// left that root to the service account), and names its directory for the
// sudo command; a dedicated directory the service cannot write stays
// not_writable. The fixture names its own tree the shared root, as the
// tests cannot install under /opt/gpuworks.
func TestSelfUpgradeBlockerInTheSharedRoot(t *testing.T) {
	settings, dir, restarts := installedTree(t)
	var asked []string
	settings.inSharedRoot = func(layout selfinstall.Layout) bool {
		asked = append(asked, layout.Dir)
		return layout.Dir == dir
	}
	// An unmigrated shared root, as an older installer left it: the service
	// account's, 2775. The write probe would pass here, and the console used
	// to offer the upgrade, which then failed when the migration asked for
	// root; it is refused at the entry instead.
	if err := os.Chmod(dir, 0o2775); err != nil {
		t.Fatal(err)
	}
	probe, err := os.CreateTemp(dir, ".write-probe-*")
	if err != nil {
		t.Fatalf("the unmigrated shared root must be writable for this case: %v", err)
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())
	if got := settings.SelfUpgradeBlocker(); got != "shared_root" {
		t.Fatalf("a writable, unmigrated shared root: blocker = %q, want shared_root", got)
	}
	if got := settings.InstallDir(); got != dir {
		t.Fatalf("install dir = %q, want %q", got, dir)
	}
	if len(asked) != 1 || asked[0] != dir {
		t.Fatalf("shared-root check asked about %q, want the install directory %q", asked, dir)
	}
	_, err = settings.Upgrade(context.Background(), bytes.NewReader(releaseArchive(t, "v2.0.0")), "admin", dto.ServerUpgradeSelection{})
	var settingsErr *api.ServerSettingsError
	if !errors.As(err, &settingsErr) || settingsErr.Code != api.ErrorServerUpgradeUnavailable || settingsErr.Params["reason"] != "shared_root" {
		t.Fatalf("upgrade in the shared root: err = %v", err)
	}
	binary, _ := os.ReadFile(filepath.Join(dir, "gpuworks"))
	if !bytes.Contains(binary, []byte("gpuworks v1.0.0")) || *restarts != 0 {
		t.Fatalf("a refused upgrade replaced the binary or restarted: %q, restarts = %d", binary, *restarts)
	}
	if os.Geteuid() == 0 {
		t.Log("running as root: the unwritable cases need a non-root account")
		return
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if got := settings.SelfUpgradeBlocker(); got != "shared_root" {
		t.Fatalf("a root-owned shared root: blocker = %q, want shared_root", got)
	}
	settings.inSharedRoot = func(selfinstall.Layout) bool { return false }
	if got := settings.SelfUpgradeBlocker(); got != "not_writable" {
		t.Fatalf("a dedicated directory the service cannot write: blocker = %q, want not_writable", got)
	}
}

func TestSelfUpgradeSwapsTheBinaryAndRestarts(t *testing.T) {
	settings, dir, restarts := installedTree(t)
	started, err := settings.Upgrade(context.Background(), bytes.NewReader(releaseArchive(t, "v2.0.0")), "admin", dto.ServerUpgradeSelection{})
	if err != nil {
		t.Fatal(err)
	}
	if started.From != version.Version || started.To != "v2.0.0" || started.Backup == "" || *restarts != 1 {
		t.Fatalf("started = %+v, restarts = %d", started, *restarts)
	}
	binary, _ := os.ReadFile(filepath.Join(dir, "gpuworks"))
	if !bytes.Contains(binary, []byte("gpuworks v2.0.0")) {
		t.Fatalf("binary = %q", binary)
	}
	if _, err := os.Stat(started.Backup); err != nil {
		t.Fatalf("backup: %v", err)
	}
	// The next start is the new binary's first.
	guard, err := selfinstall.GuardStart(selfinstall.NewLayout(dir, filepath.Join(dir, "data"), ""), "v2.0.0", selfinstall.ModeSystemd, time.Now())
	if err != nil || guard.Pending == nil || guard.Pending.To != "v2.0.0" || guard.Pending.By != "admin" {
		t.Fatalf("guard = %+v, %v", guard, err)
	}
}

func TestSelfUpgradeRefusals(t *testing.T) {
	saved := version.Version
	t.Cleanup(func() { version.Version = saved })
	version.Version = "v1.0.0"
	for name, tc := range map[string]struct {
		archive []byte
		code    string
	}{
		"same release":   {archive: releaseArchive(t, "v1.0.0"), code: api.ErrorServerAlreadyAtRelease},
		"local build":    {archive: releaseArchive(t, "dev"), code: api.ErrorServerUpgradeArchiveInvalid},
		"not an archive": {archive: []byte("<html>"), code: api.ErrorServerUpgradeArchiveInvalid},
		// It would never confirm or roll back its own start; the CLI installs it.
		"release from before console upgrades": {archive: legacyReleaseArchive(t, "v0.9.0"), code: messages.ErrorServerUpgradeConsoleProtocolTooOld},
	} {
		t.Run(name, func(t *testing.T) {
			settings, dir, restarts := installedTree(t)
			_, err := settings.Upgrade(context.Background(), bytes.NewReader(tc.archive), "admin", dto.ServerUpgradeSelection{})
			var settingsErr *api.ServerSettingsError
			if !errors.As(err, &settingsErr) || settingsErr.Code != tc.code {
				t.Fatalf("err = %v, want %s", err, tc.code)
			}
			if *restarts != 0 {
				t.Fatal("a refused upgrade restarted the server")
			}
			binary, _ := os.ReadFile(filepath.Join(dir, "gpuworks"))
			if !bytes.Contains(binary, []byte("gpuworks v1.0.0")) {
				t.Fatalf("binary changed: %q", binary)
			}
		})
	}
	settings, _, _ := installedTree(t)
	settings.restart = nil
	_, err := settings.Upgrade(context.Background(), bytes.NewReader(releaseArchive(t, "v2.0.0")), "admin", dto.ServerUpgradeSelection{})
	var settingsErr *api.ServerSettingsError
	if !errors.As(err, &settingsErr) || settingsErr.Code != api.ErrorServerUpgradeUnavailable || settingsErr.Params["reason"] != "no_service_manager" {
		t.Fatalf("err = %v", err)
	}
}

// A control-plane cluster member is never upgraded from its console: the
// swap would replace one member's server and leave its database process and
// the other members behind.
func TestSelfUpgradeIsBlockedOnAClusterMember(t *testing.T) {
	settings, dir, restarts := installedTree(t)
	marker := filepath.Join(settings.cfg.DataDir, "cluster-enrollment", "config.json")
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(`{"storage_tier":"standard"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := settings.SelfUpgradeBlocker(); got != "cluster_member" {
		t.Fatalf("blocker = %q", got)
	}
	_, err := settings.Upgrade(context.Background(), bytes.NewReader(releaseArchive(t, "v2.0.0")), "admin", dto.ServerUpgradeSelection{})
	var settingsErr *api.ServerSettingsError
	if !errors.As(err, &settingsErr) || settingsErr.Code != api.ErrorServerUpgradeUnavailable || settingsErr.Params["reason"] != "cluster_member" {
		t.Fatalf("err = %v", err)
	}
	if *restarts != 0 {
		t.Fatal("a refused upgrade restarted the server")
	}
	binary, _ := os.ReadFile(filepath.Join(dir, "gpuworks"))
	if !bytes.Contains(binary, []byte("gpuworks v1.0.0")) {
		t.Fatalf("binary changed: %q", binary)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "backups")); len(entries) != 0 {
		t.Fatalf("a refused upgrade left a backup: %v", entries)
	}
	// A second database member blocks it too, without the enrollment file.
	other, _, _ := installedTree(t)
	membership := filepath.Join(other.cfg.DataDir, "gpuworks.db.dqlite", "cluster.yaml")
	if err := os.MkdirAll(filepath.Dir(membership), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(membership, []byte("- ID: 1\n  Address: 10.0.0.1:9001\n- ID: 2\n  Address: 10.0.0.2:9001\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := other.SelfUpgradeBlocker(); got != "cluster_member" {
		t.Fatalf("blocker with two database members = %q", got)
	}
}

// The console never switches editions: a release of another edition is
// refused with its own code and the editions as parameters, and nothing is
// swapped or restarted.
func TestSelfUpgradeRefusesAnotherEdition(t *testing.T) {
	settings, dir, restarts := installedTree(t)
	archive := releaseArchiveWith(t, "v2.0.0", `  `+selfinstall.ConsoleUpgradeProtocolCommand+`) echo 1 ;;`+"\n"+
		`  `+selfinstall.EditionCommand+`) echo acme ;;`+"\n")
	_, err := settings.Upgrade(context.Background(), bytes.NewReader(archive), "admin", dto.ServerUpgradeSelection{})
	var settingsErr *api.ServerSettingsError
	if !errors.As(err, &settingsErr) || settingsErr.Code != messages.ErrorServerEditionMismatch ||
		settingsErr.Params["release"] != "v2.0.0" || settingsErr.Params["release_edition"] != "acme" || settingsErr.Params["edition"] != "community" {
		t.Fatalf("err = %#v", err)
	}
	// The way out is the release package's own install (ADR 0093): an
	// upgrade by the installed binary, with or without
	// --allow-edition-change, does not switch.
	if !strings.Contains(settingsErr.Fallback, "install --dir") || strings.Contains(settingsErr.Fallback, "--allow-edition-change") {
		t.Fatalf("fallback = %q", settingsErr.Fallback)
	}
	if *restarts != 0 {
		t.Fatal("a refused upgrade restarted the server")
	}
	binary, _ := os.ReadFile(filepath.Join(dir, "gpuworks"))
	if !bytes.Contains(binary, []byte("gpuworks v1.0.0")) {
		t.Fatalf("binary changed: %q", binary)
	}
}

func TestUpdateChannelIsKeptInServerYAML(t *testing.T) {
	settings, dir, _ := installedTree(t)
	if channel, editable := settings.UpdateChannel(); channel != version.Channel || !editable {
		t.Fatalf("default channel = %q editable %v, want the build's", channel, editable)
	}
	if err := settings.SetUpdateChannel("release"); err != nil {
		t.Fatal(err)
	}
	if channel, _ := settings.UpdateChannel(); channel != "release" {
		t.Fatalf("channel after the switch = %q", channel)
	}
	file, err := serverconfig.Load(serverconfig.Path(dir))
	if err != nil || file.UpdateChannel != "release" || len(file.Listen.Console) != 1 {
		t.Fatalf("server.yaml = %+v, %v", file, err)
	}
	var settingsErr *api.ServerSettingsError
	if err := settings.SetUpdateChannel("preview"); !errors.As(err, &settingsErr) || settingsErr.Code != api.ErrorUpdateChannelInvalid {
		t.Fatalf("unknown channel = %v", err)
	}
	unconfigured := newServerSettings(Config{}, nil, nil)
	if _, editable := unconfigured.UpdateChannel(); editable {
		t.Fatal("a server without server.yaml cannot keep a channel")
	}
	if err := unconfigured.SetUpdateChannel("release"); !errors.As(err, &settingsErr) || settingsErr.Code != api.ErrorUpdateChannelReadOnly {
		t.Fatalf("read-only switch = %v", err)
	}
	// The next start reads the saved channel.
	restarted := newServerSettings(Config{ConfigPath: serverconfig.Path(dir), UpdateChannel: file.UpdateChannel}, nil, nil)
	if channel, _ := restarted.UpdateChannel(); channel != "release" {
		t.Fatalf("channel after a restart = %q", channel)
	}
}

func TestAutoCheckUpdatesIsKeptInServerYAML(t *testing.T) {
	settings, dir, _ := installedTree(t)
	if on, editable := settings.AutoCheckUpdates(); !on || !editable {
		t.Fatalf("default = %v editable %v, want on", on, editable)
	}
	if err := settings.SetAutoCheckUpdates(false); err != nil {
		t.Fatal(err)
	}
	if on, _ := settings.AutoCheckUpdates(); on {
		t.Fatal("still on after the switch")
	}
	file, err := serverconfig.Load(serverconfig.Path(dir))
	if err != nil || file.AutoCheckUpdates == nil || *file.AutoCheckUpdates || len(file.Listen.Console) != 1 {
		t.Fatalf("server.yaml = %+v, %v", file, err)
	}
	unconfigured := newServerSettings(Config{}, nil, nil)
	var settingsErr *api.ServerSettingsError
	if err := unconfigured.SetAutoCheckUpdates(false); !errors.As(err, &settingsErr) || settingsErr.Code != api.ErrorUpdateAutoCheckReadOnly {
		t.Fatalf("read-only switch = %v", err)
	}
	if on, editable := unconfigured.AutoCheckUpdates(); !on || editable {
		t.Fatalf("a server without server.yaml = %v editable %v", on, editable)
	}
	restarted := newServerSettings(Config{ConfigPath: serverconfig.Path(dir), ManualUpdateChecks: true}, nil, nil)
	if on, _ := restarted.AutoCheckUpdates(); on {
		t.Fatal("a restart forgot the switch")
	}
	if err := settings.SetAutoCheckUpdates(true); err != nil {
		t.Fatal(err)
	}
	if file, err := serverconfig.Load(serverconfig.Path(dir)); err != nil || file.AutoCheckUpdates != nil {
		t.Fatalf("switching on must remove the key: %+v, %v", file, err)
	}
}

// The installation's name for the update channel is stable, differs between
// installations, and does not contain the secret it is derived from.
func TestInstallIDIsAOneWayDerivativeOfTheMasterSecret(t *testing.T) {
	a, again, b := installIDOf("secret-a"), installIDOf("secret-a"), installIDOf("secret-b")
	if a != again || a == b || len(a) != 16 || strings.Contains(a, "secret") {
		t.Fatalf("ids = %q %q %q", a, again, b)
	}
}

// docs/adr/0108: over the replicated database the server takes no live copy
// (the new release copies the stopped replica at its first start), and a
// release that would not do that is refused with its own code.
func TestSelfUpgradeOnTheReplicatedDatabase(t *testing.T) {
	saved := version.Version
	t.Cleanup(func() { version.Version = saved })
	version.Version = "v1.0.0"

	settings, dir, restarts := installedTree(t)
	settings.replicated = true
	settings.snapshot = func(string) error { t.Fatal("a live snapshot was taken of the replicated database"); return nil }
	_, err := settings.Upgrade(context.Background(), bytes.NewReader(releaseArchive(t, "v2.0.0")), "admin", dto.ServerUpgradeSelection{})
	var settingsErr *api.ServerSettingsError
	if !errors.As(err, &settingsErr) || settingsErr.Code != messages.ErrorServerUpgradeConsoleProtocolTooOld ||
		settingsErr.Params["release"] != "v2.0.0" || settingsErr.Params["required"] != 2 {
		t.Fatalf("protocol 1 over the replica: err = %v", err)
	}
	if *restarts != 0 {
		t.Fatal("a refused upgrade restarted the server")
	}

	protocol2 := releaseArchiveWith(t, "v2.0.0", `  `+selfinstall.ConsoleUpgradeProtocolCommand+`) echo 2 ;;`+"\n")
	started, err := settings.Upgrade(context.Background(), bytes.NewReader(protocol2), "admin", dto.ServerUpgradeSelection{})
	if err != nil || *restarts != 1 {
		t.Fatalf("protocol 2 over the replica: %+v, %v", started, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "tmp", "upgrade-pending.json"))
	if err != nil || !strings.Contains(string(raw), `"replica_pending": true`) {
		t.Fatalf("marker = %s, %v", raw, err)
	}
}
