package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/hostidentity"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
)

// unitFiles stands in for the installer's runner under sudo on a unit
// directory inside the test's root: it carries out the file commands the
// hook issues as coreutils would, records each one, fails the commands
// named in fail, and refuses one that is not escalated, names a program
// other than those, or touches a path outside the root.
type unitFiles struct {
	t    *testing.T
	root string
	cmds []string
	fail map[string]error
}

func newUnitFiles(t *testing.T) *unitFiles {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "systemd"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &unitFiles{t: t, root: root, fail: map[string]error{}}
}

func (u *unitFiles) layout() selfinstall.Layout {
	l := selfinstall.NewLayout("/opt/gpuworks", "", "")
	l.UnitDir = filepath.Join(u.root, "systemd")
	return l
}

func (u *unitFiles) dropDir() string { return filepath.Join(u.root, "systemd", "gpuworks.service.d") }

func (u *unitFiles) Run(ctx context.Context, c selfinstall.Command) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	line := c.Path + " " + strings.Join(c.Args, " ")
	if !c.Sudo {
		u.t.Fatalf("%s is not escalated", line)
	}
	u.cmds = append(u.cmds, line)
	if err := u.fail[c.Path]; err != nil {
		return err
	}
	args := slices.DeleteFunc(slices.Clone(c.Args), func(a string) bool { return a == "--" })
	path := func(p string) string {
		if !strings.HasPrefix(p, u.root+string(filepath.Separator)) {
			u.t.Fatalf("%s touches %s outside the test root", line, p)
		}
		return p
	}
	switch {
	case c.Path == "mkdir" && slices.Equal(args[:1], []string{"-p"}) && len(args) == 2:
		return os.MkdirAll(path(args[1]), 0o755)
	case c.Path == "tee" && len(args) == 1:
		body, err := io.ReadAll(c.Stdin)
		if err != nil {
			return err
		}
		return os.WriteFile(path(args[0]), body, 0o600)
	case c.Path == "chmod" && len(args) == 2 && args[0] == "0644":
		return os.Chmod(path(args[1]), 0o644)
	case c.Path == "rm" && len(args) >= 2 && args[0] == "-f":
		for _, p := range args[1:] {
			if err := os.Remove(path(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	u.t.Fatalf("unexpected command %s", line)
	return nil
}

func (u *unitFiles) Output(context.Context, selfinstall.Command) (string, error) {
	return "", errors.New("the host identity hook reads no command output")
}

// put writes a file into the drop-in directory.
func (u *unitFiles) put(name, content string, mode os.FileMode) {
	u.t.Helper()
	if err := os.MkdirAll(u.dropDir(), 0o755); err != nil {
		u.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(u.dropDir(), name), []byte(content), mode); err != nil {
		u.t.Fatal(err)
	}
}

// names lists the drop-in directory.
func (u *unitFiles) names() []string {
	u.t.Helper()
	entries, err := os.ReadDir(u.dropDir())
	if err != nil {
		u.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func linuxHook(t *testing.T) {
	t.Helper()
	saved := hostIdentityGOOS
	hostIdentityGOOS = "linux"
	t.Cleanup(func() { hostIdentityGOOS = saved })
}

func testLayout(t *testing.T) selfinstall.Layout {
	t.Helper()
	l := selfinstall.NewLayout("/opt/gpuworks", "", "")
	l.UnitDir = "/etc/systemd/system"
	return l
}

// coreUnit is the unit the core install hook gives the drop-in.
const coreUnit = selfinstall.ServiceName + ".service"

const hostIdentityHeader = "# Written by gpuworks install: copies the host identity files only root may read.\n[Service]\n"

// The drop-in of the default service account, and of a unit run as root,
// as docs/reference/install-layout.md shows it.
func TestHostIdentityDropInGolden(t *testing.T) {
	steps := func(group string) string {
		return "Environment=GPUWORKS_HOST_IDENTITY_DIR=/run/gpuworks/host-identity.gpuworks.service\n" +
			"ExecStartPre=-+/usr/bin/install -d -m 0755 -o root -g root /run/gpuworks\n" +
			"ExecStartPre=-+/bin/rm -rf /run/gpuworks/host-identity.gpuworks.service\n" +
			"ExecStartPre=-+/usr/bin/install -d -m 0755 -o root -g root /run/gpuworks/host-identity.gpuworks.service\n" +
			"ExecStartPre=-+/usr/bin/install -m 0440 -o root -g " + group + " /sys/class/dmi/id/product_uuid /run/gpuworks/host-identity.gpuworks.service/product_uuid\n" +
			"ExecStartPre=-+/usr/bin/install -m 0440 -o root -g " + group + " /sys/class/dmi/id/board_serial /run/gpuworks/host-identity.gpuworks.service/board_serial\n"
	}
	for group, want := range map[string]string{
		"gpuworks": hostIdentityHeader + steps("gpuworks"),
		"":         hostIdentityHeader + steps("root"),
	} {
		got, err := hostIdentityDropInContent(group)
		if err != nil || got != want {
			t.Errorf("group %q: drop-in =\n%s%v\nwant\n%s", group, got, err, want)
		}
	}
}

// Root runs only install(1) and rm(1) on fixed paths: never the server
// binary, never a path the service account owns. The run directory is made
// root's with mode 0755 first, so nothing but root can put anything in it
// from then on; then the unit's own copy directory, the one the drop-in
// tells the server, is removed, whatever it is, and made afresh the same
// way, so the group can reach the copies and only root can add, rename or
// remove one. Each copy is of a root-only source the reader names, into
// that directory, owned by root with mode 0440 so the service group reads
// it and cannot write it. Nothing names another unit's directory: the
// drop-in names gpuworks.service's, written out, the directory the reader
// takes by default, and leaves nothing for systemd to expand.
func TestHostIdentityDropInRootRunsOnlySystemToolsOnFixedPaths(t *testing.T) {
	layout := testLayout(t)
	content, err := hostIdentityDropInContent("gpusvc")
	if err != nil {
		t.Fatal(err)
	}
	if unitCopyDir != hostidentity.CopyDirOf(coreUnit) || unitCopyDir != hostidentity.DefaultCopyDir || hostidentity.CopyDirFrom(unitCopyDir) != unitCopyDir {
		t.Fatalf("gpuworks.service copies into %s, the reader takes %s by default", unitCopyDir, hostidentity.DefaultCopyDir)
	}
	dir := func(path string) []string {
		return []string{"/usr/bin/install", "-d", "-m", "0755", "-o", "root", "-g", "root", path}
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")[2:]
	if want := "Environment=" + hostidentity.CopyDirEnv + "=" + unitCopyDir; lines[0] != want || strings.ContainsAny(lines[0], "%\"'\\$ ") {
		t.Fatalf("first line = %s, want %s with nothing systemd would expand or unquote", lines[0], want)
	}
	var copies []hostidentity.RootOnlyFile
	for i, line := range lines[1:] {
		cmd, ok := strings.CutPrefix(line, "ExecStartPre=-+")
		if !ok {
			t.Fatalf("not a privileged pre-start step that may fail: %s", line)
		}
		argv := strings.Fields(cmd)
		if (argv[0] != "/usr/bin/install" && argv[0] != "/bin/rm") || strings.Contains(cmd, layout.Binary()) || strings.Contains(cmd, layout.Dir) {
			t.Fatalf("root runs something other than install or rm on fixed paths: %s", line)
		}
		if strings.ContainsAny(cmd, "%\"'\\$") {
			t.Fatalf("a word systemd would unquote or expand: %s", line)
		}
		switch i {
		case 0:
			if !slices.Equal(argv, dir(hostidentity.RunDir)) {
				t.Fatalf("first step = %s, want the run directory made root's", line)
			}
		case 1:
			if !slices.Equal(argv, []string{"/bin/rm", "-rf", unitCopyDir}) {
				t.Fatalf("second step = %s, want the unit's copy directory removed", line)
			}
		case 2:
			if !slices.Equal(argv, dir(unitCopyDir)) {
				t.Fatalf("third step = %s, want the unit's copy directory made afresh", line)
			}
		default:
			if argv[0] != "/usr/bin/install" || !slices.Equal(argv[1:7], []string{"-m", "0440", "-o", "root", "-g", "gpusvc"}) || len(argv) != 9 {
				t.Fatalf("copy step = %s", line)
			}
			if filepath.Dir(argv[8]) != unitCopyDir {
				t.Fatalf("copy outside %s: %s", unitCopyDir, line)
			}
			copies = append(copies, hostidentity.RootOnlyFile{Source: argv[7], Name: filepath.Base(argv[8])})
		}
	}
	if !slices.Equal(copies, hostidentity.RootOnlyFiles()) {
		t.Fatalf("copies = %+v, want every root-only file once: %+v", copies, hostidentity.RootOnlyFiles())
	}
}

// A group is quoted as the unit's ExecStart quotes an argument; one a unit
// file would still reinterpret (a line break, a "$") is refused.
func TestHostIdentityDropInQuotesOrRefusesTheGroup(t *testing.T) {
	for _, group := range []string{"a\nb", "$G", "a\rb"} {
		if got, err := hostIdentityDropInContent(group); err == nil {
			t.Errorf("group %q accepted:\n%s", group, got)
		}
	}
	for group, want := range map[string]string{
		"domain users": `-g "domain users" /sys/class/dmi/id/product_uuid`,
		"g%h":          `-g "g%%h" /sys/class/dmi/id/product_uuid`,
	} {
		got, err := hostIdentityDropInContent(group)
		if err != nil || !strings.Contains(got, want) {
			t.Errorf("group %q: drop-in = %q, %v; want %s", group, got, err, want)
		}
	}
}

// An installation an earlier release set up has its drop-in, which ran a
// protected copy of the server binary as root, and that copy: install and
// upgrade replace the drop-in with the new one and then remove the copy,
// keep every other drop-in, and change nothing when run again. Every
// command is a system file tool run through sudo.
func TestHostIdentityHookReplacesTheEarlierReleasesDropIn(t *testing.T) {
	linuxHook(t)
	u := newUnitFiles(t)
	u.put("host-identity.conf", "[Service]\nExecStartPre=-+"+u.dropDir()+"/host-identity-exec host-identity --write /run/gpuworks/host-identity.json --group gpuworks\n", 0o644)
	u.put(legacyHostIdentityExecutable, "earlier server binary", 0o555)
	u.put("override.conf", "[Service]\nNice=5\n", 0o644)
	layout := u.layout()
	for range 2 {
		u.cmds = nil
		if err := (hostIdentityHook{}).Install(context.Background(), u, layout, "gpuworks"); err != nil {
			t.Fatal(err)
		}
		conf := filepath.Join(u.dropDir(), "host-identity.conf")
		want := []string{
			"mkdir -p " + u.dropDir(),
			"tee " + conf,
			"chmod 0644 " + conf,
			"rm -f -- " + filepath.Join(u.dropDir(), "host-identity-exec"),
		}
		if !slices.Equal(u.cmds, want) {
			t.Fatalf("commands =\n%s\nwant\n%s", strings.Join(u.cmds, "\n"), strings.Join(want, "\n"))
		}
		got, err := os.ReadFile(conf)
		if wantConf, _ := hostIdentityDropInContent("gpuworks"); err != nil || string(got) != wantConf {
			t.Fatalf("drop-in = %q, %v", got, err)
		}
		if st, err := os.Stat(conf); err != nil || st.Mode().Perm() != 0o644 {
			t.Fatalf("drop-in mode = %v, %v", st, err)
		}
		if names := u.names(); !slices.Equal(names, []string{"host-identity.conf", "override.conf"}) {
			t.Fatalf("drop-in directory = %q", names)
		}
	}
}

// Uninstall removes the drop-in and an earlier release's protected copy,
// only those, and finds nothing to do when run again.
func TestHostIdentityHookUninstallRemovesOnlyItsFiles(t *testing.T) {
	linuxHook(t)
	u := newUnitFiles(t)
	u.put("host-identity.conf", "[Service]\n", 0o644)
	u.put(legacyHostIdentityExecutable, "earlier server binary", 0o555)
	u.put("override.conf", "[Service]\nNice=5\n", 0o644)
	for range 2 {
		if err := (hostIdentityHook{}).Uninstall(context.Background(), u, u.layout()); err != nil {
			t.Fatal(err)
		}
		if names := u.names(); !slices.Equal(names, []string{"override.conf"}) {
			t.Fatalf("drop-in directory = %q", names)
		}
	}
	if want := "rm -f " + filepath.Join(u.dropDir(), "host-identity.conf"); u.cmds[0] != want {
		t.Fatalf("first command = %s, want %s", u.cmds[0], want)
	}
}

// A failing step stops the hook with its error. The earlier release's copy
// stays while the drop-in that runs it could not be replaced or removed.
func TestHostIdentityHookPropagatesFailures(t *testing.T) {
	linuxHook(t)
	for _, tool := range []string{"mkdir", "tee", "chmod", "rm"} {
		t.Run(tool, func(t *testing.T) {
			u := newUnitFiles(t)
			u.put(legacyHostIdentityExecutable, "earlier server binary", 0o555)
			u.fail[tool] = errors.New("read-only file system")
			if err := (hostIdentityHook{}).Install(context.Background(), u, u.layout(), "gpuworks"); err == nil || !strings.Contains(err.Error(), "read-only") {
				t.Fatalf("install = %v", err)
			}
			if !slices.Contains(u.names(), legacyHostIdentityExecutable) {
				t.Fatal("the earlier copy is gone though the hook failed")
			}
			if tool != "rm" {
				return
			}
			if err := (hostIdentityHook{}).Uninstall(context.Background(), u, u.layout()); err == nil || !strings.Contains(err.Error(), "read-only") {
				t.Fatalf("uninstall = %v", err)
			}
		})
	}
	u := newUnitFiles(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (hostIdentityHook{}).Install(ctx, u, u.layout(), "root"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled install = %v", err)
	}
}

// Without a unit directory, or off Linux, the hook runs nothing.
func TestHostIdentityHookNeedsSystemdOnLinux(t *testing.T) {
	u := newUnitFiles(t)
	layout := u.layout()
	saved := hostIdentityGOOS
	t.Cleanup(func() { hostIdentityGOOS = saved })
	hostIdentityGOOS = "darwin"
	if err := (hostIdentityHook{}).Install(context.Background(), u, layout, "gpuworks"); err != nil {
		t.Fatal(err)
	}
	hostIdentityGOOS = "linux"
	layout.UnitDir = ""
	if err := (hostIdentityHook{}).Install(context.Background(), u, layout, "gpuworks"); err != nil {
		t.Fatal(err)
	}
	if err := (hostIdentityHook{}).Uninstall(context.Background(), u, layout); err != nil {
		t.Fatal(err)
	}
	if len(u.cmds) != 0 {
		t.Fatalf("commands = %q", u.cmds)
	}
}

// The core hook runs before the build's on install and after them on
// uninstall.
func TestCoreInstallHookComesFirst(t *testing.T) {
	hooks := Options{InstallHooks: []selfinstall.InstallHook{nopHook{}}}.installHooks(testLayout(t))
	if len(hooks) != 2 {
		t.Fatalf("hooks = %#v", hooks)
	}
	if _, ok := hooks[0].(hostIdentityHook); !ok {
		t.Fatalf("first hook = %T", hooks[0])
	}
	if _, ok := (Options{}).installHooks(testLayout(t))[0].(hostIdentityHook); !ok {
		t.Fatal("the community build lacks the core hook")
	}
}

// The server binary has no host identity subcommand: nothing runs it as
// root, so "host-identity" is an unknown command, and a build may give the
// name to a command of its own.
func TestHostIdentityIsNotABuiltInCommand(t *testing.T) {
	var stderr bytes.Buffer
	if code := Run(discardLog(), []string{"host-identity", "--write", "/run/gpuworks/host-identity.json"}, &stderr, Options{}); code != 2 {
		t.Fatalf("host-identity exits %d: %s", code, stderr.String())
	}
	ran := false
	opt := Options{Commands: []Command{{Name: "host-identity", Run: func(context.Context, Env, []string) error { ran = true; return nil }}}}
	if code := Run(discardLog(), []string{"host-identity"}, io.Discard, opt); code != 0 || !ran {
		t.Fatalf("a build's own host-identity = %d, ran %v", code, ran)
	}
}
