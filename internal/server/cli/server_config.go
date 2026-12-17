package cli

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/server/serverconfig"
)

// loadServerConfig reads server.yaml. On the first start of an installation
// the file has no listen section yet; the address the default route leaves
// from is detected and written back, so the file always shows what the server
// binds. A caller-provided address (--addr)
// replaces the section for this run and skips detection.
func loadServerConfig(path string, addrGiven bool, host serverconfig.Host) (serverconfig.File, error) {
	file, err := serverconfig.Load(path)
	if err != nil {
		return serverconfig.File{}, err
	}
	if !file.Listen.Empty() || addrGiven {
		return file, nil
	}
	ip, err := serverconfig.DetectIP(host)
	if err != nil {
		return serverconfig.File{}, err
	}
	file.Listen = serverconfig.Listen{Console: []string{net.JoinHostPort(ip.String(), serverconfig.DefaultPort)}}
	if err := serverconfig.SetListen(path, file.Listen); err != nil {
		return serverconfig.File{}, fmt.Errorf("record the detected listen address in %s: %w", path, err)
	}
	return file, nil
}

// applyServerConfig copies the file into the configuration, except where a
// flag named on the command line already set the value.
func applyServerConfig(cfg *app.Config, file serverconfig.File, given map[string]bool) {
	cfg.TrustedOrigins = file.TrustedOrigins
	cfg.PeerRelay = file.PeerRelay
	cfg.Sections = file.Extensions
	cfg.Plugins = file.Plugins
	cfg.TLSCertFile, cfg.TLSKeyFile = file.TLSCertFile, file.TLSKeyFile
	cfg.OutboundAllowPrivateHosts = append([]string(nil), file.OutboundAllowPrivateHosts...)
	cfg.OutboundRestrictPrivateHosts = file.OutboundRestrictPrivateHosts
	if len(file.StorageProbeRoots) > 0 {
		cfg.StorageProbeRoots = append([]string(nil), file.StorageProbeRoots...)
	}
	if file.StorageDeniedPaths != nil {
		cfg.StorageDeniedPaths = append([]string{}, (*file.StorageDeniedPaths)...)
	}
	if given["addr"] {
		cfg.ListenOverridden = !file.Listen.Empty()
	} else {
		cfg.Listen = file.Listen
	}
	if !given["data"] && file.DataDir != "" {
		cfg.DataDir = file.DataDir
	}
	if !given["trusted-proxies"] && len(file.TrustedProxies) > 0 {
		cfg.TrustedProxies = strings.Join(file.TrustedProxies, ",")
	}
	if !given["proxy-protocol-from"] && len(file.ProxyProtocolFrom) > 0 {
		cfg.ProxyProtocolFrom = strings.Join(file.ProxyProtocolFrom, ",")
	}
	if !given["metrics-retention"] && file.MetricsRetention != "" {
		if d, err := time.ParseDuration(file.MetricsRetention); err == nil && d > 0 {
			cfg.MetricsRetention = d
		}
	}
	if d, err := time.ParseDuration(file.SessionIdleTimeout); err == nil && d > 0 {
		cfg.SessionIdleTimeout = d
	}
	if d, err := time.ParseDuration(file.SessionMaxLifetime); err == nil && d > 0 {
		cfg.SessionMaxLifetime = d
	}
	if file.Auth.LocalPassword != "" {
		cfg.AuthLocalPassword = file.Auth.LocalPassword
	}
	if file.Auth.External.Provision != "" {
		cfg.AuthExternalProvision = file.Auth.External.Provision
	}
	if file.UdockerBundleSource != "" {
		cfg.UdockerBundleSource = file.UdockerBundleSource
	}
	cfg.SSHProxy = strings.TrimSpace(file.SSHProxy)
	cfg.UpdateChannel = file.UpdateChannel
	cfg.ManualUpdateChecks = file.AutoCheckUpdates != nil && !*file.AutoCheckUpdates
	cfg.UsageReportOff = file.UsageReport != nil && !*file.UsageReport
	// Test and CI environments switch it off without touching server.yaml.
	if strings.EqualFold(os.Getenv("GPUWORKS_USAGE_REPORT"), "off") {
		cfg.UsageReportOff = true
	}
}

// preServerYAMLEnv are the variables a unit written before server.yaml (by a
// release before v26.11.0) passes to serve, each with the flag that replaces
// it. That unit starts serve without --config; this release no longer reads
// them, so it refuses to start rather than come up on a default data
// directory beside an installation whose database it does not see.
var preServerYAMLEnv = []struct{ name, flag string }{
	{"GPUWORKS_ADDR", "addr"},
	{"GPUWORKS_DATA_DIR", "data"},
	{"GPUWORKS_TRUSTED_PROXIES", "trusted-proxies"},
}

// preServerYAMLEnvSet lists the variables of preServerYAMLEnv that are set
// and whose flag was not given.
func preServerYAMLEnvSet(given map[string]bool, getenv func(string) string) []string {
	var found []string
	for _, v := range preServerYAMLEnv {
		if strings.TrimSpace(getenv(v.name)) != "" && !given[v.flag] {
			found = append(found, v.name)
		}
	}
	return found
}

// refusePreServerYAMLEnv refuses serve without --config when one of those
// variables is set and its flag was not given. dir is the directory of the
// program, which is the installation directory such a unit starts.
func refusePreServerYAMLEnv(configGiven bool, given map[string]bool, getenv func(string) string, dir string) error {
	found := preServerYAMLEnvSet(given, getenv)
	if configGiven || len(found) == 0 {
		return nil
	}
	names := strings.Join(found, ", ")
	return selfinstall.PreServerYAMLRefusal(dir, names+" set for serve without --config", names)
}

// warnIgnoredPreServerYAMLEnv says once, at start, that serve with --config
// ignores those variables. Releases up to v26.12 still read them where
// server.yaml left the value out, so an operator's own override that relied
// on that would otherwise stop working without a word.
func warnIgnoredPreServerYAMLEnv(log *slog.Logger, configPath string, given map[string]bool, getenv func(string) string) {
	if configPath == "" {
		return
	}
	if found := preServerYAMLEnvSet(given, getenv); len(found) > 0 {
		log.Warn("environment variables ignored; set these values in server.yaml or with flags", "vars", strings.Join(found, ","), "config", configPath)
	}
}

// programDir is the directory of the running program, or "." when it cannot
// be found.
func programDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe)
}
