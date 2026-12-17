package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/serverconfig"
	"gpuworks.ai/gpuworks/internal/storagerules"
	"gpuworks.ai/gpuworks/internal/testenv"
)

func routeHost(ip string) serverconfig.Host {
	return serverconfig.Host{RouteIP: func() (net.IP, error) { return net.ParseIP(ip), nil }}
}

func TestFirstStartDetectsAndRecordsTheListenAddress(t *testing.T) {
	path := filepath.Join(t.TempDir(), serverconfig.FileName)
	if err := os.WriteFile(path, []byte("# written by install\ndata_dir: /srv/data\n"), 0o664); err != nil {
		t.Fatal(err)
	}
	file, err := loadServerConfig(path, false, routeHost("192.0.2.156"))
	if err != nil || len(file.Listen.Console) != 1 || file.Listen.Console[0] != "192.0.2.156:8800" || file.DataDir != "/srv/data" {
		t.Fatalf("first start = %+v, %v", file, err)
	}
	reloaded, err := serverconfig.Load(path)
	if err != nil || reloaded.Listen.Console[0] != "192.0.2.156:8800" {
		t.Fatalf("detected address not written back: %+v, %v", reloaded, err)
	}
	// Later starts keep what the file says, even if the route changed.
	file, err = loadServerConfig(path, false, routeHost("10.9.9.9"))
	if err != nil || file.Listen.Console[0] != "192.0.2.156:8800" {
		t.Fatalf("second start = %+v, %v", file, err)
	}
}

func TestFirstStartFailsWithoutAnAddressToBind(t *testing.T) {
	path := filepath.Join(t.TempDir(), serverconfig.FileName)
	if err := os.WriteFile(path, nil, 0o664); err != nil {
		t.Fatal(err)
	}
	none := serverconfig.Host{
		RouteIP:    func() (net.IP, error) { return nil, errors.New("network is unreachable") },
		Interfaces: func() ([]serverconfig.Interface, error) { return nil, nil },
	}
	if _, err := loadServerConfig(path, false, none); !errors.Is(err, serverconfig.ErrNoAddress) {
		t.Fatalf("err = %v", err)
	}
	// --addr needs no detection.
	if _, err := loadServerConfig(path, true, none); err != nil {
		t.Fatalf("--addr run: %v", err)
	}
	if _, err := loadServerConfig(filepath.Join(t.TempDir(), "missing.yaml"), false, none); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file err = %v", err)
	}
}

func TestFlagsOverrideTheFile(t *testing.T) {
	file := serverconfig.File{
		Listen:  serverconfig.Listen{Console: []string{"10.0.0.1:8800"}},
		DataDir: "/file/data", TrustedProxies: []string{"10.0.0.0/8", "::1/128"},
		ProxyProtocolFrom: []string{"192.0.2.21", "192.0.2.22/32"},
		MetricsRetention:  "168h", UdockerBundleSource: "/bundle",
		SessionIdleTimeout: "2h", SessionMaxLifetime: "72h",
	}
	cfg := app.DefaultConfig()
	applyServerConfig(&cfg, file, map[string]bool{})
	if len(cfg.Listen.Console) != 1 || cfg.ListenOverridden || cfg.DataDir != "/file/data" ||
		cfg.TrustedProxies != "10.0.0.0/8,::1/128" || cfg.ProxyProtocolFrom != "192.0.2.21,192.0.2.22/32" || cfg.MetricsRetention != 168*time.Hour ||
		cfg.UdockerBundleSource != "/bundle" || cfg.SessionIdleTimeout != 2*time.Hour || cfg.SessionMaxLifetime != 72*time.Hour {
		t.Fatalf("file values = %+v", cfg)
	}

	cfg = app.DefaultConfig()
	cfg.Addr, cfg.DataDir, cfg.ProxyProtocolFrom = "127.0.0.1:9000", "/flag/data", "198.51.100.21"
	applyServerConfig(&cfg, file, map[string]bool{"addr": true, "data": true, "proxy-protocol-from": true})
	if !cfg.Listen.Empty() || !cfg.ListenOverridden || cfg.Addr != "127.0.0.1:9000" || cfg.DataDir != "/flag/data" || cfg.ProxyProtocolFrom != "198.51.100.21" {
		t.Fatalf("flag values = %+v", cfg)
	}
}

func TestServerSecurityPolicyComesOnlyFromTheHostConfiguration(t *testing.T) {
	cfg := app.DefaultConfig()
	applyServerConfig(&cfg, serverconfig.File{TLSCertFile: "cert.pem", TLSKeyFile: "key.pem", OutboundAllowPrivateHosts: []string{"models.corp"}, StorageProbeRoots: []string{"/srv/models"}}, nil)
	if cfg.TLSCertFile != "cert.pem" || cfg.TLSKeyFile != "key.pem" || len(cfg.OutboundAllowPrivateHosts) != 1 || cfg.OutboundAllowPrivateHosts[0] != "models.corp" || len(cfg.StorageProbeRoots) != 1 || cfg.StorageProbeRoots[0] != "/srv/models" {
		t.Fatalf("security policy not applied: %+v", cfg)
	}
	cfg = app.DefaultConfig()
	applyServerConfig(&cfg, serverconfig.File{}, nil)
	if len(cfg.StorageProbeRoots) != 3 || len(cfg.OutboundAllowPrivateHosts) != 0 || cfg.TLSCertFile != "" {
		t.Fatalf("empty file discarded security defaults: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.StorageDeniedPaths, storagerules.DefaultDeniedPaths()) {
		t.Fatalf("absent storage_denied_paths dropped the built-in list: %v", cfg.StorageDeniedPaths)
	}
	for _, denied := range [][]string{{}, {"/opt/gpuworks"}} {
		cfg = app.DefaultConfig()
		applyServerConfig(&cfg, serverconfig.File{StorageDeniedPaths: &denied}, nil)
		if cfg.StorageDeniedPaths == nil || !reflect.DeepEqual(cfg.StorageDeniedPaths, denied) {
			t.Fatalf("storage_denied_paths %v applied as %v", denied, cfg.StorageDeniedPaths)
		}
	}
}

// A unit written before server.yaml passes its settings as Environment lines
// and starts serve without --config. This release no longer reads them, so
// serve refuses with the same code install and upgrade use, instead of
// starting on a default data directory that does not hold the installation's
// database.
func TestRefusePreServerYAMLEnv(t *testing.T) {
	env := func(vars map[string]string) func(string) string {
		return func(name string) string { return vars[name] }
	}
	all := map[string]string{"GPUWORKS_ADDR": ":8800", "GPUWORKS_DATA_DIR": "/opt/gpuworks/server/data", "GPUWORKS_TRUSTED_PROXIES": "127.0.0.1/32"}
	for _, tc := range []struct {
		name   string
		config bool
		given  map[string]bool
		vars   map[string]string
		found  string
	}{
		{name: "old unit", vars: all, found: "GPUWORKS_ADDR, GPUWORKS_DATA_DIR, GPUWORKS_TRUSTED_PROXIES"},
		{name: "data only", vars: map[string]string{"GPUWORKS_DATA_DIR": "/srv/data"}, found: "GPUWORKS_DATA_DIR"},
		{name: "flag replaces one", vars: all, given: map[string]bool{"addr": true}, found: "GPUWORKS_DATA_DIR, GPUWORKS_TRUSTED_PROXIES"},
		{name: "flags replace all", vars: all, given: map[string]bool{"addr": true, "data": true, "trusted-proxies": true}},
		{name: "with --config", config: true, vars: all},
		{name: "blank", vars: map[string]string{"GPUWORKS_ADDR": "  ", "GPUWORKS_DATA_DIR": ""}},
		{name: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := refusePreServerYAMLEnv(tc.config, tc.given, env(tc.vars), "/opt/gpuworks/server")
			if tc.found == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			var product *messages.ProductError
			if !errors.As(err, &product) || product.Code() != messages.ErrorInstallationPredatesServerYAML {
				t.Fatalf("err = %v", err)
			}
			if p := product.Params(); p["dir"] != "/opt/gpuworks/server" || p["found"] != tc.found ||
				p["fix"] != "gpuworks install --dir /opt/gpuworks/server" {
				t.Fatalf("params = %v", p)
			}
			if !strings.Contains(err.Error(), "v26.11 or v26.12") {
				t.Fatalf("fallback = %q", err.Error())
			}
		})
	}
}

// With --config the variables are not read, and serve says so once rather
// than drop an operator's override without a word.
func TestServeWithConfigWarnsAboutIgnoredPreServerYAMLEnv(t *testing.T) {
	env := map[string]string{"GPUWORKS_ADDR": ":8800", "GPUWORKS_DATA_DIR": "/srv/data"}
	getenv := func(name string) string { return env[name] }
	for _, tc := range []struct {
		name   string
		config string
		given  map[string]bool
		want   string
	}{
		{name: "with config", config: "/opt/gpuworks/server/server.yaml", want: "vars=GPUWORKS_ADDR,GPUWORKS_DATA_DIR"},
		{name: "flag given", config: "/opt/gpuworks/server/server.yaml", given: map[string]bool{"addr": true}, want: "vars=GPUWORKS_DATA_DIR"},
		{name: "without config", config: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			warnIgnoredPreServerYAMLEnv(slog.New(slog.NewTextHandler(&out, nil)), tc.config, tc.given, getenv)
			if tc.want == "" {
				if out.Len() != 0 {
					t.Fatalf("log = %s", out.String())
				}
				return
			}
			if got := out.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, tc.want) {
				t.Fatalf("log = %s", got)
			}
		})
	}
}

// serve refuses before it creates anything: the working directory an old
// unit starts it in stays empty, and the refusal is logged with its code.
func TestServeRefusesAUnitWrittenBeforeServerYAML(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	work := t.TempDir()
	t.Chdir(work)
	data := filepath.Join(t.TempDir(), "srv-data")
	t.Setenv("GPUWORKS_DATA_DIR", data)
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))

	// The held address makes a serve that does not refuse fail at the bind
	// rather than run, after it created its data directory.
	code := Run(log, []string{"serve", "--addr", held.Addr().String(), "--recovery-enabled=false"}, io.Discard, Options{})

	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if got := out.String(); !strings.Contains(got, "code="+messages.ErrorInstallationPredatesServerYAML) ||
		!strings.Contains(got, "params.found=GPUWORKS_DATA_DIR") {
		t.Fatalf("log = %s", got)
	}
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Fatalf("working directory = %v, %v", entries, err)
	}
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("data directory: %v", err)
	}
}

func TestSessionDurationsInServerYAMLKeepDefaultsWhenInvalid(t *testing.T) {
	for _, value := range []string{"", "invalid", "0", "-1h"} {
		t.Run(value, func(t *testing.T) {
			cfg := app.DefaultConfig()
			applyServerConfig(&cfg, serverconfig.File{SessionIdleTimeout: value, SessionMaxLifetime: value}, nil)
			if cfg.SessionIdleTimeout != 24*time.Hour || cfg.SessionMaxLifetime != 7*24*time.Hour {
				t.Fatalf("invalid duration %q changed defaults: idle=%v max=%v", value, cfg.SessionIdleTimeout, cfg.SessionMaxLifetime)
			}
		})
	}
}

func TestServerYAMLAutoCheckUpdatesReachesTheConfiguration(t *testing.T) {
	off, on := false, true
	for _, tc := range []struct {
		name       string
		file       *bool
		wantManual bool
	}{{"absent means automatic", nil, false}, {"true", &on, false}, {"false", &off, true}} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg app.Config
			applyServerConfig(&cfg, serverconfig.File{AutoCheckUpdates: tc.file}, map[string]bool{})
			if cfg.ManualUpdateChecks != tc.wantManual {
				t.Fatalf("ManualUpdateChecks = %v, want %v", cfg.ManualUpdateChecks, tc.wantManual)
			}
		})
	}
}

func TestPeerRelayHostConfigurationReachesStartup(t *testing.T) {
	raw := serverconfig.PeerRelay{RateLimitKiBPerSecond: 8192, BurstKiB: 32, NoProgressTimeout: "3m", ConfirmationTimeout: "7m"}
	cfg := app.DefaultConfig()
	applyServerConfig(&cfg, serverconfig.File{PeerRelay: raw}, nil)
	if !reflect.DeepEqual(cfg.PeerRelay, raw) {
		t.Fatalf("relay host config lost: %+v", cfg.PeerRelay)
	}
	applyServerConfig(&cfg, serverconfig.File{}, nil)
	if !reflect.DeepEqual(cfg.PeerRelay, serverconfig.PeerRelay{}) {
		t.Fatalf("omitted file policy retained previous settings: %+v", cfg.PeerRelay)
	}
	got, err := cfg.PeerRelay.Policy()
	if err != nil || got.RateLimitBytesPerSecond != 64<<20 {
		t.Fatalf("omitted host config no safe default: %+v %v", got, err)
	}
}

// server.yaml's auth.local_password reaches the runtime configuration as
// written; absent leaves it empty, which the session policy reads as all.
func TestAuthLocalPasswordReachesTheConfiguration(t *testing.T) {
	cfg := app.DefaultConfig()
	applyServerConfig(&cfg, serverconfig.File{Auth: serverconfig.Auth{LocalPassword: serverconfig.LocalPasswordLocalAdmin}}, nil)
	if cfg.AuthLocalPassword != serverconfig.LocalPasswordLocalAdmin {
		t.Fatalf("local_admin mapped to %q", cfg.AuthLocalPassword)
	}
	cfg = app.DefaultConfig()
	applyServerConfig(&cfg, serverconfig.File{}, nil)
	if cfg.AuthLocalPassword != "" {
		t.Fatalf("an absent auth.local_password mapped to %q", cfg.AuthLocalPassword)
	}
}

// Follow serve's configuration path. As with Nginx's default proxy_pass,
// the upstream sees an HTTP Host different from the browser's HTTPS Origin.
func TestTrustedProxyConsoleLoginAndPasswordChange(t *testing.T) {
	const origin = "https://console.example:18800"
	for _, tc := range []struct{ name, metadata, config string }{
		{"browser metadata", "same-origin", ""},
		{"configured browser origin", "", "trusted_origins: ['" + origin + "']\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), serverconfig.FileName)
			if err := os.WriteFile(path, []byte("trusted_proxies: ['127.0.0.1/32']\n"+tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := loadServerConfig(path, true, serverconfig.Host{})
			if err != nil {
				t.Fatal(err)
			}
			env := testenv.NewOnDiskConfigured(t, func(cfg *app.Config) { applyServerConfig(cfg, file, nil) })
			client := &http.Client{Timeout: 10 * time.Second}
			var cookie *http.Cookie
			post := func(endpoint, body string, wantStatus int, wantCode string) []*http.Cookie {
				t.Helper()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, env.URL()+"/api/v1/auth/"+endpoint, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Origin", origin)
				if tc.metadata != "" {
					req.Header.Set("Sec-Fetch-Site", tc.metadata)
				}
				if cookie != nil {
					req.AddCookie(cookie)
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != wantStatus {
					t.Fatalf("%s: got %d, want %d", endpoint, resp.StatusCode, wantStatus)
				}
				if wantCode != "" {
					var failure struct{ Code string }
					if err := json.NewDecoder(resp.Body).Decode(&failure); err != nil || failure.Code != wantCode {
						t.Fatalf("%s: error code %q, want %q", endpoint, failure.Code, wantCode)
					}
				}
				return resp.Cookies()
			}
			loginBody := func(password string) string {
				return `{"username":"admin","password":"` + password + `"}`
			}
			const newPassword = "GPUWorks@2026"
			changeBody := func(current string) string {
				return `{"current_password":"` + current + `","new_password":"` + newPassword + `"}`
			}
			post("login", loginBody("incorrect-password"), http.StatusUnauthorized, "INVALID_CREDENTIALS")
			cookies := post("login", loginBody(testenv.AdminPassword), http.StatusOK, "")
			if len(cookies) != 1 || cookies[0].Name != "gpuworks_session" || !cookies[0].Secure || !cookies[0].HttpOnly {
				t.Fatal("expected a Secure HttpOnly session cookie")
			}
			cookie = cookies[0]
			post("password", changeBody("incorrect-password"), http.StatusBadRequest, "CURRENT_PASSWORD_INVALID")
			cleared := false
			for _, c := range post("password", changeBody(testenv.AdminPassword), http.StatusOK, "") {
				if c.Name == cookie.Name && c.MaxAge < 0 {
					cleared = c.Secure
				}
			}
			if !cleared {
				t.Fatal("password change did not clear the Secure cookie")
			}
			cookie = nil
			post("login", loginBody(newPassword), http.StatusOK, "")
		})
	}
}

// uninstall, restart and stop log their failure as install and upgrade do:
// in a build with an error-code mapping the line carries the refusal's code
// and params, and nothing in the installation changes.
func TestInstalledCommandsLogTheRefusalsCode(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "install.json"), []byte(`{"version":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mapped := Options{ErrorCodes: func(err error) error { return err }}
	for _, args := range [][]string{
		{"uninstall", "--dir", dir, "--yes"},
		{"restart", "--dir", dir},
		{"stop", "--dir", dir},
	} {
		t.Run(args[0], func(t *testing.T) {
			var out bytes.Buffer
			code := Run(slog.New(slog.NewTextHandler(&out, nil)), args, io.Discard, mapped)
			if code != 1 {
				t.Fatalf("exit code = %d", code)
			}
			if got := out.String(); !strings.Contains(got, "code="+messages.ErrorInstallationPredatesServerYAML) ||
				!strings.Contains(got, "params.fix=") {
				t.Fatalf("log = %s", got)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
				t.Fatalf("%s = %v, %v", dir, entries, err)
			}
		})
	}
}

// serve with --config reaches the warning: the line is in its log file.
func TestServeWithConfigLogsTheIgnoredVariables(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	dir := t.TempDir()
	config := filepath.Join(dir, serverconfig.FileName)
	if err := os.WriteFile(config, []byte("data_dir: "+filepath.Join(dir, "data")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(dir, "logs", "gpuworks-server.log")
	t.Setenv("GPUWORKS_DATA_DIR", filepath.Join(dir, "elsewhere"))

	// The held address makes serve exit at the bind once it has logged.
	code := Run(slog.New(slog.NewTextHandler(io.Discard, nil)), []string{"serve", "--config", config,
		"--addr", held.Addr().String(), "--log-file", logFile, "--recovery-enabled=false"}, io.Discard, Options{})

	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); !strings.Contains(got, "environment variables ignored") || !strings.Contains(got, "vars=GPUWORKS_DATA_DIR") {
		t.Fatalf("log:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "elsewhere")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the ignored data directory was used: %v", err)
	}
}
