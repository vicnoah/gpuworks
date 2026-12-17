package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/version"
)

// upgradingServer stands in for the app's server settings: it records the
// archive a console upgrade hands it.
type upgradingServer struct {
	StaticServerSettings
	blocker    string
	installDir string
	err        error
	archives   []string
	by         []string
	// refuseData is ReleaseRefusedByData's answer by release id; asked
	// records each question as "<release>@<built at>".
	refuseData map[string]error
	asked      []string
}

func (s *upgradingServer) ReleaseRefusedByData(release, builtAt string) error {
	s.asked = append(s.asked, release+"@"+builtAt)
	return s.refuseData[release]
}

func (s *upgradingServer) SelfUpgradeBlocker() string { return s.blocker }
func (s *upgradingServer) InstallDir() string         { return s.installDir }

func (s *upgradingServer) Upgrade(_ context.Context, archive io.Reader, by string, target dto.ServerUpgradeSelection) (dto.ServerUpgradeStarted, error) {
	data, err := io.ReadAll(archive)
	if err != nil {
		return dto.ServerUpgradeStarted{}, err
	}
	s.archives = append(s.archives, string(data))
	s.by = append(s.by, by)
	if s.err != nil {
		return dto.ServerUpgradeStarted{}, s.err
	}
	return dto.ServerUpgradeStarted{From: version.Version, To: "rel-0001", Backup: "/opt/gpuworks/server/backups/x.tar.gz"}, nil
}

func newUpgradeRun(t *testing.T, server *upgradingServer, channel *testChannel) *imageManifestRun {
	t.Helper()
	run := newImageManifestRun(t)
	run.deps.Server = server
	if channel != nil {
		run.deps.Outside = channel.sources()
	}
	run.router = Router(run.deps)
	return run
}

func TestUpgradeServerFromTheChannel(t *testing.T) {
	server := &upgradingServer{}
	channel := newTestChannel(t)
	run := newUpgradeRun(t, server, channel)

	rec := run.do(http.MethodPost, "/api/v1/updates/server", "", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != `{"from":"`+version.Version+`","to":"rel-0001","backup":"/opt/gpuworks/server/backups/x.tar.gz"}`+"\n" {
		t.Fatalf("body = %s", rec.Body.String())
	}
	// The archive handed over is the channel's file for this platform,
	// checked against the index on the way.
	if len(server.archives) != 1 || server.archives[0] != "archive rel-0001" {
		t.Fatalf("archives = %q", server.archives)
	}
	if len(server.by) != 1 || server.by[0] == "" {
		t.Fatalf("by = %q, want the administrator's name", server.by)
	}
	asked := strings.Join(channel.requested(), ",")
	if !strings.Contains(asked, "releases/rel-0001/gpuworks-rel-0001-"+runtime.GOOS+"-"+runtime.GOARCH+".tar.gz") {
		t.Fatalf("requested = %s", asked)
	}
}

func TestUpgradeServerFromTheChannelRefusals(t *testing.T) {
	for _, tc := range []struct {
		name      string
		server    *upgradingServer
		prepare   func(*testChannel)
		buildDate string
		status    int
		code      string
	}{
		{name: "no service manager", server: &upgradingServer{blocker: "no_service_manager"}, status: http.StatusConflict, code: ErrorServerUpgradeUnavailable},
		{name: "already current", server: &upgradingServer{}, status: http.StatusConflict, code: ErrorServerAlreadyAtRelease,
			prepare: func(c *testChannel) { c.publishServer(version.Version) }},
		{name: "the channel offers an older release", server: &upgradingServer{}, status: http.StatusConflict, code: ErrorServerNewerThanRelease,
			buildDate: "2026-12-01T00:00:00Z"},
		{name: "no build for this platform", server: &upgradingServer{}, status: http.StatusNotFound, code: ErrorUpdateNotPublished,
			prepare: func(c *testChannel) {
				c.index.Server.Files[0].OS = "plan9"
				c.sign()
			}},
		{name: "archive altered on the source", server: &upgradingServer{}, status: http.StatusBadGateway, code: ErrorUpdateDownloadFailed,
			prepare: func(c *testChannel) {
				c.replace(c.index.Server.Files[0].Path, []byte("archive rel-0001, but tampered"))
			}},
		{name: "no source answers", server: &upgradingServer{}, status: http.StatusBadGateway, code: ErrorUpdateSourcesUnavailable,
			prepare: func(c *testChannel) { c.fail("nightly/index.json", http.StatusServiceUnavailable) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := newTestChannel(t)
			if tc.prepare != nil {
				tc.prepare(channel)
			}
			if tc.buildDate != "" {
				saved := version.BuildDate
				version.BuildDate = tc.buildDate
				t.Cleanup(func() { version.BuildDate = saved })
			}
			run := newUpgradeRun(t, tc.server, channel)
			rec := run.do(http.MethodPost, "/api/v1/updates/server", "", "")
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("status = %d %s, want %d %s", rec.Code, rec.Body.String(), tc.status, tc.code)
			}
			if len(tc.server.archives) != 0 {
				t.Fatalf("a refused upgrade reached the server: %q", tc.server.archives)
			}
		})
	}
}

func TestUpgradeServerFromAnUpload(t *testing.T) {
	server := &upgradingServer{}
	run := newUpgradeRun(t, server, nil)
	rec := run.do(http.MethodPost, "/api/v1/updates/server/upload", "application/gzip", "uploaded archive bytes")
	if rec.Code != http.StatusAccepted || len(server.archives) != 1 || server.archives[0] != "uploaded archive bytes" {
		t.Fatalf("upload = %d %s, archives %q", rec.Code, rec.Body.String(), server.archives)
	}

	server.err = &ServerSettingsError{Code: ErrorServerUpgradeArchiveInvalid, Fallback: "not an archive", Params: map[string]any{"detail": "gzip: invalid header"}}
	rec = run.do(http.MethodPost, "/api/v1/updates/server/upload", "application/gzip", "junk")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), ErrorServerUpgradeArchiveInvalid) || !strings.Contains(rec.Body.String(), "gzip: invalid header") {
		t.Fatalf("invalid archive = %d %s", rec.Code, rec.Body.String())
	}
	server.err = &ServerSettingsError{Code: messages.ErrorServerUpgradeConsoleProtocolTooOld, Fallback: "release v2.0.0 cannot be installed from the console",
		Params: map[string]any{"release": "v2.0.0", "required": 2}}
	rec = run.do(http.MethodPost, "/api/v1/updates/server/upload", "application/gzip", "protocol 1 over the replica")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"SERVER_UPGRADE_CONSOLE_PROTOCOL_TOO_OLD"`) ||
		!strings.Contains(rec.Body.String(), `"params":{"release":"v2.0.0","required":2}`) {
		t.Fatalf("console protocol too old = %d %s", rec.Code, rec.Body.String())
	}
	server.err = &ServerSettingsError{Code: messages.ErrorServerEditionMismatch, Fallback: "release v2.0.0 is the acme edition",
		Params: map[string]any{"release": "v2.0.0", "release_edition": "acme", "edition": "community"}}
	rec = run.do(http.MethodPost, "/api/v1/updates/server/upload", "application/gzip", "other edition")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"SERVER_EDITION_MISMATCH"`) ||
		!strings.Contains(rec.Body.String(), `"params":{"edition":"community","release":"v2.0.0","release_edition":"acme"}`) {
		t.Fatalf("edition mismatch = %d %s", rec.Code, rec.Body.String())
	}
	server.err = &ServerSettingsError{Code: messages.ErrorServerReleaseTooOldForData, Fallback: "this server's data has had more than one tenant",
		Params: map[string]any{"release": "v26.11.4", "needs": "v26.12.0", "marker": "tenancy", "version": 2}}
	rec = run.do(http.MethodPost, "/api/v1/updates/server/upload", "application/gzip", "below the floor")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"SERVER_RELEASE_TOO_OLD_FOR_DATA"`) ||
		!strings.Contains(rec.Body.String(), `"params":{"marker":"tenancy","needs":"v26.12.0","release":"v26.11.4","version":2}`) {
		t.Fatalf("release too old for the data = %d %s", rec.Code, rec.Body.String())
	}
	server.err = errors.New("disk full")
	if rec = run.do(http.MethodPost, "/api/v1/updates/server/upload", "application/gzip", "x"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("failure = %d %s", rec.Code, rec.Body.String())
	}

	blocked := &upgradingServer{blocker: "not_writable"}
	run = newUpgradeRun(t, blocked, nil)
	rec = run.do(http.MethodPost, "/api/v1/updates/server/upload", "application/gzip", "x")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"reason":"not_writable"`) || len(blocked.archives) != 0 {
		t.Fatalf("blocked upload = %d %s", rec.Code, rec.Body.String())
	}
}

func TestUpdatesSaysWhetherTheServerCanUpgradeItself(t *testing.T) {
	channel := newTestChannel(t)
	run := newUpgradeRun(t, &upgradingServer{}, channel)
	if s := getUpdateStatus(t, run).Server; !s.SelfUpgrade || s.SelfUpgradeBlocker != "" {
		t.Fatalf("server = %+v", s)
	}
	run = newUpgradeRun(t, &upgradingServer{blocker: "no_service_manager", installDir: "/opt/gpuworks/server"}, channel)
	var raw struct {
		Server map[string]any `json:"server"`
	}
	rec := run.do(http.MethodGet, "/api/v1/updates", "", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	// The installation directory comes along, so the page can offer the
	// command that puts the server under a supervisor.
	if raw.Server["self_upgrade"] != false || raw.Server["self_upgrade_blocker"] != "no_service_manager" ||
		raw.Server["install_dir"] != "/opt/gpuworks/server" {
		t.Fatalf("server = %v", raw.Server)
	}
}

// Whether the page offers a command, and which, is the server's: it sends
// upgrade_command for every server that cannot upgrade itself but can be
// upgraded with the CLI on its host, and none otherwise - a server that
// upgrades itself, a cluster member (the single-server command refuses
// there), and an installed server nothing would restart (supervising it is
// the fix, not the CLI). Without an online channel the command takes a
// downloaded archive. The page builds no command of its own (GWKS-944).
func TestUpdatesSendTheUpgradeCommandForEveryBlocker(t *testing.T) {
	cases := []struct {
		blocker, installDir string
		online, offline     string // the expected server object's tail
	}{
		{"", "/opt/gpuworks/server",
			`"self_upgrade":true,"install_dir":"/opt/gpuworks/server"}`,
			`"self_upgrade":true,"install_dir":"/opt/gpuworks/server"}`},
		{"not_writable", "/opt/gpuworks/server",
			`"self_upgrade_blocker":"not_writable","install_dir":"/opt/gpuworks/server","upgrade_command":"sudo gpuworks upgrade"}`,
			`"self_upgrade_blocker":"not_writable","install_dir":"/opt/gpuworks/server","upgrade_command":"sudo gpuworks upgrade --archive \u003cfile\u003e"}`},
		{"not_installed", "",
			`"self_upgrade_blocker":"not_installed","upgrade_command":"sudo gpuworks upgrade"}`,
			`"self_upgrade_blocker":"not_installed","upgrade_command":"sudo gpuworks upgrade --archive \u003cfile\u003e"}`},
		{"not_installed_binary", "/opt/gpuworks/server",
			`"self_upgrade_blocker":"not_installed_binary","install_dir":"/opt/gpuworks/server","upgrade_command":"sudo gpuworks upgrade"}`,
			`"self_upgrade_blocker":"not_installed_binary","install_dir":"/opt/gpuworks/server","upgrade_command":"sudo gpuworks upgrade --archive \u003cfile\u003e"}`},
		// Started without an installation: nothing to supervise, the CLI it is.
		{"no_service_manager", "",
			`"self_upgrade_blocker":"no_service_manager","upgrade_command":"sudo gpuworks upgrade"}`,
			`"self_upgrade_blocker":"no_service_manager","upgrade_command":"sudo gpuworks upgrade --archive \u003cfile\u003e"}`},
		// No upgrade command; the supervise commands that fix it follow
		// (TestUpdatesSendTheSuperviseCommandsForAnInstalledServerNothingRestarts).
		{"no_service_manager", "/opt/gpuworks/server",
			`"self_upgrade_blocker":"no_service_manager","install_dir":"/opt/gpuworks/server","supervise_host_command":`,
			`"self_upgrade_blocker":"no_service_manager","install_dir":"/opt/gpuworks/server","supervise_host_command":`},
		{"cluster_member", "/opt/gpuworks/server",
			`"self_upgrade_blocker":"cluster_member","install_dir":"/opt/gpuworks/server"}`,
			`"self_upgrade_blocker":"cluster_member","install_dir":"/opt/gpuworks/server"}`},
		{"shared_root", "/opt/gpuworks",
			`"self_upgrade_blocker":"shared_root","install_dir":"/opt/gpuworks","upgrade_command":"sudo /opt/gpuworks/gpuworks upgrade"}`,
			`"self_upgrade_blocker":"shared_root","install_dir":"/opt/gpuworks","upgrade_command":"sudo /opt/gpuworks/gpuworks upgrade --archive \u003cfile\u003e"}`},
	}
	for _, c := range cases {
		name := c.blocker
		if name == "" {
			name = "self_upgrade"
		}
		t.Run(name+"_"+map[bool]string{true: "dir", false: "nodir"}[c.installDir != ""], func(t *testing.T) {
			run := newUpgradeRun(t, &upgradingServer{blocker: c.blocker, installDir: c.installDir}, newTestChannel(t))
			rec := run.do(http.MethodGet, "/api/v1/updates", "", "")
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), c.online) {
				t.Fatalf("online: updates = %d %s, want the server to end with %s", rec.Code, rec.Body.String(), c.online)
			}
			offline, _, _ := noChannelRun(t)
			offline.deps.Server = &upgradingServer{blocker: c.blocker, installDir: c.installDir}
			offline.router = Router(offline.deps)
			rec = offline.do(http.MethodGet, "/api/v1/updates", "", "")
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), c.offline) {
				t.Fatalf("offline: updates = %d %s, want the server to end with %s", rec.Code, rec.Body.String(), c.offline)
			}
		})
	}
}

// An installed server nothing would restart is fixed by putting it behind
// its supervisor, and the two commands that do it are the server's: on its
// host `restart --dir` hands it to the supervisor, and in a container the
// supervised serve becomes the start command. Every other server gets
// neither, and the page builds none of its own (GWKS-975).
func TestUpdatesSendTheSuperviseCommandsForAnInstalledServerNothingRestarts(t *testing.T) {
	cases := []struct {
		blocker, installDir string
		tail                string // the expected server object's tail
	}{
		{"no_service_manager", "/opt/gpuworks/server",
			`"self_upgrade_blocker":"no_service_manager","install_dir":"/opt/gpuworks/server",` +
				`"supervise_host_command":"/opt/gpuworks/server/gpuworks restart --dir /opt/gpuworks/server",` +
				`"supervise_container_command":"/opt/gpuworks/server/gpuworks serve --supervise --config /opt/gpuworks/server/server.yaml"}`},
		// Started without an installation: nothing to supervise, the CLI it is.
		{"no_service_manager", "",
			`"self_upgrade_blocker":"no_service_manager","upgrade_command":"sudo gpuworks upgrade"}`},
		{"", "/opt/gpuworks/server",
			`"self_upgrade":true,"install_dir":"/opt/gpuworks/server"}`},
		{"not_writable", "/opt/gpuworks/server",
			`"self_upgrade_blocker":"not_writable","install_dir":"/opt/gpuworks/server","upgrade_command":"sudo gpuworks upgrade"}`},
		{"cluster_member", "/opt/gpuworks/server",
			`"self_upgrade_blocker":"cluster_member","install_dir":"/opt/gpuworks/server"}`},
		{"shared_root", "/opt/gpuworks",
			`"self_upgrade_blocker":"shared_root","install_dir":"/opt/gpuworks","upgrade_command":"sudo /opt/gpuworks/gpuworks upgrade"}`},
	}
	for _, c := range cases {
		name := c.blocker
		if name == "" {
			name = "self_upgrade"
		}
		t.Run(name+"_"+map[bool]string{true: "dir", false: "nodir"}[c.installDir != ""], func(t *testing.T) {
			run := newUpgradeRun(t, &upgradingServer{blocker: c.blocker, installDir: c.installDir}, newTestChannel(t))
			rec := run.do(http.MethodGet, "/api/v1/updates", "", "")
			if rec.Code != http.StatusOK || !strings.HasSuffix(serverObject(t, rec.Body.Bytes()), c.tail) {
				t.Fatalf("updates = %d %s, want the server object to end with %s", rec.Code, rec.Body.String(), c.tail)
			}
			// The supervise commands do not depend on the channel.
			offline, _, _ := noChannelRun(t)
			offline.deps.Server = &upgradingServer{blocker: c.blocker, installDir: c.installDir}
			offline.router = Router(offline.deps)
			rec = offline.do(http.MethodGet, "/api/v1/updates", "", "")
			got := serverObject(t, rec.Body.Bytes())
			if want := strings.Contains(c.tail, "supervise_"); strings.Contains(got, "supervise_") != want ||
				(want && !strings.HasSuffix(got, c.tail)) {
				t.Fatalf("offline: server = %s, want supervise commands %v as %s", got, want, c.tail)
			}
		})
	}
}

// serverObject is the literal "server" object of an updates answer, as sent.
func serverObject(t *testing.T, body []byte) string {
	t.Helper()
	var out struct {
		Server json.RawMessage `json:"server"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("updates body %s: %v", body, err)
	}
	return string(out.Server)
}

// An install in the agent's shared root says so, names its directory and
// sends the whole command that upgrades it on its host, which the page only
// shows and copies; the field names and their order are the wire contract.
func TestUpdatesNamesTheSharedRootAndItsDirectory(t *testing.T) {
	run := newUpgradeRun(t, &upgradingServer{blocker: "shared_root", installDir: "/opt/gpuworks"}, newTestChannel(t))
	rec := run.do(http.MethodGet, "/api/v1/updates", "", "")
	want := `"self_upgrade":false,"self_upgrade_blocker":"shared_root","install_dir":"/opt/gpuworks","upgrade_command":"sudo /opt/gpuworks/gpuworks upgrade"}`
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("updates = %d %s, want the server to end with %s", rec.Code, rec.Body.String(), want)
	}
	// Without an online channel the command takes a downloaded archive.
	offline, _, _ := noChannelRun(t)
	offline.deps.Server = &upgradingServer{blocker: "shared_root", installDir: "/opt/gpuworks"}
	offline.router = Router(offline.deps)
	rec = offline.do(http.MethodGet, "/api/v1/updates", "", "")
	want = `"self_upgrade":false,"self_upgrade_blocker":"shared_root","install_dir":"/opt/gpuworks","upgrade_command":"sudo /opt/gpuworks/gpuworks upgrade --archive \u003cfile\u003e"}`
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("updates without a channel = %d %s, want the server to end with %s", rec.Code, rec.Body.String(), want)
	}
	rec = run.do(http.MethodPost, "/api/v1/updates/server/upload", "application/gzip", "x")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"SERVER_UPGRADE_UNAVAILABLE"`) || !strings.Contains(rec.Body.String(), `"params":{"reason":"shared_root"}`) {
		t.Fatalf("upload in the shared root = %d %s", rec.Code, rec.Body.String())
	}
}

func TestServerUpgradeRoutesRequireAnAdministrator(t *testing.T) {
	run := newUpgradeRun(t, &upgradingServer{}, newTestChannel(t))
	_, user := roleTestToken(t, run.store, "user")
	for _, path := range []string{"/api/v1/updates/server", "/api/v1/updates/server/upload"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("x"))
		req.Header.Set("Authorization", "Bearer "+user)
		rec := httptest.NewRecorder()
		run.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("user POST %s = %d", path, rec.Code)
		}
	}
}
