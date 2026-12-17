package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
)

// A release that speaks the start preflight and does not get to its start
// guard with the server's own arguments is refused with its own code, the
// release and what it printed, and nothing is swapped or restarted. The
// preflight is run with the arguments serve was started with
// (Config.ServeArgs).
func TestSelfUpgradeRefusesAReleaseWhosePreflightFails(t *testing.T) {
	settings, dir, restarts := installedTree(t)
	settings.cfg.ServeArgs = []string{"serve", "--config", settings.cfg.ConfigPath}
	ran := filepath.Join(t.TempDir(), "preflight-args")
	archive := releaseArchiveWith(t, "v2.0.0", `  `+selfinstall.ConsoleUpgradeProtocolCommand+`) echo 3 ;;`+"\n"+
		`  serve) echo "$@ $`+selfinstall.StartPreflightEnv+`" > '`+ran+`'; echo 'flag provided but not defined: -retired' >&2; exit 2 ;;`+"\n")
	_, err := settings.Upgrade(context.Background(), bytes.NewReader(archive), "admin", dto.ServerUpgradeSelection{})
	var settingsErr *api.ServerSettingsError
	if !errors.As(err, &settingsErr) || settingsErr.Code != messages.ErrorServerUpgradeStartPreflightFailed ||
		settingsErr.Params["release"] != "v2.0.0" || !strings.Contains(settingsErr.Params["detail"].(string), "flag provided but not defined: -retired") {
		t.Fatalf("err = %#v", err)
	}
	if got, _ := os.ReadFile(ran); strings.TrimSpace(string(got)) != "serve --config "+settings.cfg.ConfigPath+" 1" {
		t.Fatalf("the preflight ran with %q", got)
	}
	if binary, _ := os.ReadFile(filepath.Join(dir, "gpuworks")); !bytes.Contains(binary, []byte("gpuworks v1.0.0")) {
		t.Fatalf("binary changed: %q", binary)
	}
	if *restarts != 0 {
		t.Fatalf("restarted %d times", *restarts)
	}
}
