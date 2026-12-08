package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/extpkg/hostsetup"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// TestMain points host setup at empty directories of its own, so no test
// reads this host's udev rules or applied records: a host where `plugin
// host-setup` once ran would otherwise change the hooks every install,
// upgrade and uninstall test runs. A test that applies host setup sets its
// own (fakeHostSetup); one that reaches root commands without it fails.
func TestMain(m *testing.M) {
	// Installed by TestUninstallProductDropInsOnRealSystemd, this binary is
	// what systemd starts as the server, and what install asks for its
	// version. A copy of the test binary named gpuworks is a test binary
	// still unless systemd started it (INVOCATION_ID) or that test ran it.
	// INVOCATION_ID is inherited by everything a systemd service starts (a
	// CI runner is one), so a copy run with test flags, as
	// TestResetPasswordReadsServerYAMLNextToBinary does, stays a test binary.
	if filepath.Base(os.Args[0]) == installedServerName && !runsAsTestBinary(os.Args[1:]) && (os.Getenv("INVOCATION_ID") != "" || os.Getenv(installedServerEnv) == "1") {
		os.Exit(Main(os.Args[1:], Options{}))
	}
	serveStopTestChild()
	root, err := os.MkdirTemp("", "gpuworks-cli-hostsetup-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// The command-line fixtures of this package are SQLite databases, in
	// every build: a build with the cluster runtime would otherwise refuse
	// each of them as a file to convert. The tests of a replicated database
	// choose that backend themselves (useServedBackend).
	servingBackend = func() store.RuntimeBackend { return store.RuntimeBackend{} }
	newHostSetupHost = func(selfinstall.Runner) hostsetup.Host {
		return hostsetup.Host{
			RulesDir: filepath.Join(root, "rules.d"),
			Records:  hostsetup.Records{Dir: filepath.Join(root, "plugins"), Owner: os.Getuid()},
			Run:      refuseRoot{},
		}
	}
	code := m.Run()
	os.RemoveAll(root)
	os.Exit(code)
}

// runsAsTestBinary reports whether the command line is a test binary's: the
// go test runner and the tests that re-exec this binary pass -test. flags.
func runsAsTestBinary(args []string) bool {
	return len(args) > 0 && strings.HasPrefix(args[0], "-test.")
}

// installedServerName is the name install gives the binary it copies.
const installedServerName = "gpuworks"

// installedServerEnv marks the commands TestUninstallProductDropInsOnRealSystemd
// runs itself (install runs `<dir>/gpuworks version`) as the server's.
const installedServerEnv = "GPUWORKS_TEST_INSTALLED_SERVER"

type refuseRoot struct{}

func (refuseRoot) Run(context.Context, hostsetup.Cmd) error {
	return errors.New("this test did not set up host setup (fakeHostSetup)")
}
