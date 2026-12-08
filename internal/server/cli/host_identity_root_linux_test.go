//go:build linux

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/hostidentity"
)

// The rendered drop-in, run as systemd runs it, makes copies the service
// account reads and cannot change, whatever the service account left in
// /run/gpuworks while it owned it. Each step is executed as root the way
// systemd would (the "-" prefix ignores a failure), with the fixed paths
// moved under a private directory: a sysfs-like source that is root-only
// and a missing board serial (hardware without it). Both CIs run it as root
// in strict mode, GitLab's core-test job as below, GitHub's test job (first
// shard) as a test binary the runner account builds and sudo runs:
//
//	GPUWORKS_TEST_STRICT=1 go test -count=1 -run '^TestHostIdentityDropInAsRoot$' -v ./internal/server/cli
func TestHostIdentityDropInAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		if os.Getenv("GPUWORKS_TEST_STRICT") == "1" {
			t.Fatal("strict host identity root test requires root")
		}
		t.Skip("requires root; the strict CI jobs run it explicitly")
	}
	for _, tool := range []string{installTool, removeTool} {
		if _, err := os.Stat(tool); err != nil {
			t.Fatalf("%s is missing on this system: %v", tool, err)
		}
	}
	uuidName, serialName := hostidentity.RootOnlyFiles()[0].Name, hostidentity.RootOnlyFiles()[1].Name

	// The service account owned /run/gpuworks and the copy directory, and
	// left a forged copy where a copy goes, a forged copy of the board
	// serial this hardware lacks, and a forged facts file of the kind an
	// earlier release's drop-in wrote. An unprivileged process in the
	// service group then reads the copy and fails to write, replace,
	// remove or add one, and the reader picks up only what root copied.
	t.Run("a run directory the service account owned", func(t *testing.T) {
		r := newRootTree(t)
		r.source()
		copyDir := hostidentity.DefaultCopyDir
		r.mkdirOwned(hostidentity.RunDir, serviceID, 0o777)
		r.mkdirOwned(copyDir, serviceID, 0o777)
		uuidCopy, serialCopy := r.at(copyDir+"/"+uuidName), r.at(copyDir+"/"+serialName)
		r.writeOwned(uuidCopy, "forged\n", serviceID, 0o666)
		r.writeOwned(serialCopy, "FORGED-SERIAL\n", serviceID, 0o644)
		r.writeOwned(r.at(hostidentity.LegacyFile), `{"v":1,"system_uuid":"6a3b1c2d-4e5f-6071-8293-a4b5c6d7e8f9","board_serial":"FORGED-SERIAL"}`+"\n", serviceID, 0o644)

		if got := r.runDropIn(serviceID); got != copyDir {
			t.Fatalf("the drop-in tells gpuworks.service %s, want %s", got, copyDir)
		}

		r.owned(r.at(hostidentity.RunDir), os.ModeDir|0o755, 0, 0)
		r.owned(r.at(copyDir), os.ModeDir|0o755, 0, 0)
		r.owned(uuidCopy, 0o440, 0, serviceID)
		if got, _ := os.ReadFile(uuidCopy); string(got) != testUUID {
			t.Fatalf("copy = %q, want the source as it is", got)
		}
		if _, err := os.Lstat(serialCopy); !os.IsNotExist(err) {
			t.Fatalf("the forged copy of a missing source is still there: %v", err)
		}
		script := `set -u
cat "$1" > /dev/null || exit 10
if (printf x >> "$1") 2>/dev/null; then exit 11; fi
if (printf x > "$2/new") 2>/dev/null; then exit 12; fi
if mv "$1" "$2/moved" 2>/dev/null; then exit 13; fi
if rm -f "$1" 2>/dev/null && [ ! -e "$1" ]; then exit 14; fi
if chmod 0666 "$1" 2>/dev/null; then exit 15; fi
if (printf x > "$3/new") 2>/dev/null; then exit 16; fi
if mv "$2" "$3/moved" 2>/dev/null; then exit 17; fi
exit 0
`
		if out, err := r.asService(serviceID, script, uuidCopy, r.at(copyDir), r.at(hostidentity.RunDir)); err != nil {
			t.Fatalf("the service account's rights on its copy: %v: %s", err, out)
		}
		got := r.load(copyDir)
		if got.SystemUUID != "4c4c4544-0042-3510-8051-b4c04f4e3432" || got.BoardSerial != "" {
			t.Fatalf("Load = %+v, want the copied system UUID and no board serial", got)
		}
	})

	// A link the service account left where the copy directory goes is
	// removed, not followed: the root-only directory it names keeps its
	// owner, mode and contents, and the copies go into a new directory.
	t.Run("a link in place of the copy directory", func(t *testing.T) {
		r := newRootTree(t)
		r.source()
		copyDir := hostidentity.DefaultCopyDir
		r.mkdirOwned(hostidentity.RunDir, serviceID, 0o777)
		target := r.at("/root-only")
		r.mkdirOwned("/root-only", 0, 0o700)
		r.writeOwned(filepath.Join(target, "keep"), "kept\n", 0, 0o600)
		if err := os.Symlink(target, r.at(copyDir)); err != nil {
			t.Fatal(err)
		}
		if err := os.Lchown(r.at(copyDir), serviceID, serviceID); err != nil {
			t.Fatal(err)
		}

		r.runDropIn(serviceID)

		r.owned(target, os.ModeDir|0o700, 0, 0)
		entries, err := os.ReadDir(target)
		if err != nil || len(entries) != 1 || entries[0].Name() != "keep" {
			t.Fatalf("the linked directory holds %v, %v; want only what was there", entries, err)
		}
		r.owned(filepath.Join(target, "keep"), 0o600, 0, 0)
		if got, _ := os.ReadFile(filepath.Join(target, "keep")); string(got) != "kept\n" {
			t.Fatalf("the linked directory's file = %q", got)
		}
		r.owned(r.at(copyDir), os.ModeDir|0o755, 0, 0)
		r.owned(r.at(copyDir+"/"+uuidName), 0o440, 0, serviceID)
		if got := r.load(copyDir); got.SystemUUID != "4c4c4544-0042-3510-8051-b4c04f4e3432" {
			t.Fatalf("Load = %+v, want the copied system UUID", got)
		}
	})

	// Another unit's copy directory beside gpuworks.service's, root's with
	// copies for another group, as a drop-in of its own would leave it: the
	// core unit's starts remove and remake only its own directory, so the
	// other's copies stay the same files with the same owner and mode, and
	// each service account reads its own copies and not the other's.
	t.Run("another unit's copy directory", func(t *testing.T) {
		r := newRootTree(t)
		r.source()
		const otherID = 65533
		theirs := hostidentity.CopyDirOf("acme.service")
		r.mkdirOwned(hostidentity.RunDir, 0, 0o755)
		r.mkdirOwned(theirs, 0, 0o755)
		theirCopy := r.at(theirs + "/" + uuidName)
		r.writeOwned(theirCopy, testUUID, 0, 0o440)
		if err := os.Chown(theirCopy, 0, otherID); err != nil {
			t.Fatal(err)
		}
		theirsBefore := r.inode(theirCopy)
		ours := r.runDropIn(serviceID)
		oursCopy := r.at(ours + "/" + uuidName)
		r.runDropIn(serviceID)
		if r.inode(theirCopy) != theirsBefore {
			t.Fatal("this unit's start remade the other unit's copy")
		}
		r.owned(r.at(theirs), os.ModeDir|0o755, 0, 0)
		r.owned(theirCopy, 0o440, 0, otherID)
		r.owned(oursCopy, 0o440, 0, serviceID)
		read := `cat "$1" > /dev/null || exit 10
if cat "$2" > /dev/null 2>&1; then exit 11; fi
exit 0
`
		if out, err := r.asService(serviceID, read, r.at(ours+"/"+uuidName), theirCopy); err != nil {
			t.Fatalf("this unit's service account: %v: %s", err, out)
		}
		if out, err := r.asService(otherID, read, theirCopy, r.at(ours+"/"+uuidName)); err != nil {
			t.Fatalf("the other unit's service account: %v: %s", err, out)
		}
		for _, dir := range []string{ours, theirs} {
			if got := r.load(dir); got.SystemUUID != "4c4c4544-0042-3510-8051-b4c04f4e3432" {
				t.Fatalf("Load of %s = %+v, want the copied system UUID", dir, got)
			}
		}
	})

	// The facts file an earlier release's drop-in wrote, root's as that
	// writer made it, still fills what no copy does.
	t.Run("an earlier release's facts file", func(t *testing.T) {
		r := newRootTree(t)
		r.source()
		r.mkdirOwned(hostidentity.RunDir, 0, 0o755)
		r.writeOwned(r.at(hostidentity.LegacyFile), `{"v":1,"system_uuid":"6a3b1c2d-4e5f-6071-8293-a4b5c6d7e8f9","board_serial":"FROMROOT1"}`+"\n", 0, 0o440)

		copyDir := r.runDropIn(serviceID)

		got := r.load(copyDir)
		if got.SystemUUID != "4c4c4544-0042-3510-8051-b4c04f4e3432" || got.BoardSerial != "FROMROOT1" {
			t.Fatalf("Load = %+v, want the copy first, then the earlier release's file", got)
		}
	})
}

// serviceID is an account and group with no other rights here.
const serviceID = 65534

const testUUID = "4C4C4544-0042-3510-8051-B4C04F4E3432\n"

// rootTree is a private directory standing in for "/" of a host.
type rootTree struct {
	t   *testing.T
	dir string
}

func newRootTree(t *testing.T) rootTree {
	t.Helper()
	dir, err := os.MkdirTemp("", "gpuworks-host-identity-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return rootTree{t: t, dir: dir}
}

// at is the absolute path p inside the tree.
func (r rootTree) at(p string) string { return filepath.Join(r.dir, p) }

// source puts a root-only system UUID where sysfs has it, and no board
// serial.
func (r rootTree) source() {
	r.t.Helper()
	src := r.at(hostidentity.RootOnlyFiles()[0].Source)
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		r.t.Fatal(err)
	}
	r.writeOwned(src, testUUID, 0, 0o400)
}

func (r rootTree) mkdirOwned(p string, id int, mode os.FileMode) {
	r.t.Helper()
	if err := os.MkdirAll(r.at(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Chown(r.at(p), id, id); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Chmod(r.at(p), mode); err != nil {
		r.t.Fatal(err)
	}
}

func (r rootTree) writeOwned(path, data string, id int, mode os.FileMode) {
	r.t.Helper()
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Chown(path, id, id); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		r.t.Fatal(err)
	}
}

// runDropIn runs each step of the drop-in for group gid as root, as systemd
// does: the paths moved into the tree, a failure ignored as "-" does. It
// checks that the only step that failed is the copy of the board serial
// this tree lacks, and returns the copy directory the drop-in tells the
// server, as hostidentity.CopyDirFrom takes it. A step is split into words
// at blanks, as systemd splits these plain words, none quoted, escaped or
// holding a specifier (TestHostIdentityDropInRootRunsOnlySystemToolsOnFixedPaths);
// systemd's own tokenizer, and how a given systemd version runs the steps,
// are not exercised here.
func (r rootTree) runDropIn(gid int) string {
	r.t.Helper()
	content, err := hostIdentityDropInContent(strconv.Itoa(gid))
	if err != nil {
		r.t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")[2:]
	env, ok := strings.CutPrefix(lines[0], "Environment="+hostidentity.CopyDirEnv+"=")
	if !ok || hostidentity.CopyDirFrom(env) != env {
		r.t.Fatalf("the drop-in tells the server %q", lines[0])
	}
	var failed []string
	for _, line := range lines[1:] {
		cmd, ok := strings.CutPrefix(line, "ExecStartPre=-+")
		if !ok {
			r.t.Fatalf("step %q", line)
		}
		argv := strings.Fields(cmd)
		for i, a := range argv[1:] {
			if strings.HasPrefix(a, "/") {
				argv[i+1] = r.at(a)
			}
		}
		if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
			failed = append(failed, filepath.Base(argv[len(argv)-1])+": "+strings.TrimSpace(string(out)))
		}
	}
	if len(failed) != 1 || !strings.HasPrefix(failed[0], "board_serial: ") {
		r.t.Fatalf("failed steps = %q, want only the missing board serial", failed)
	}
	return env
}

// asService runs script with args as an account of uid and gid that has
// no other groups.
func (r rootTree) asService(id uint32, script string, args ...string) ([]byte, error) {
	cmd := exec.Command("/bin/sh", append([]string{"-c", script, "service"}, args...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: id, Gid: id, Groups: []uint32{}}}
	return cmd.CombinedOutput()
}

// inode is path's inode number, which a remade file does not keep.
func (r rootTree) inode(path string) uint64 {
	r.t.Helper()
	st, err := os.Lstat(path)
	if err != nil {
		r.t.Fatal(err)
	}
	return st.Sys().(*syscall.Stat_t).Ino
}

// owned checks path's type, mode, owner and group, not following a link.
func (r rootTree) owned(path string, mode os.FileMode, uid, gid uint32) {
	r.t.Helper()
	st, err := os.Lstat(path)
	if err != nil {
		r.t.Fatal(err)
	}
	sys := st.Sys().(*syscall.Stat_t)
	if st.Mode() != mode || sys.Uid != uid || sys.Gid != gid {
		r.t.Fatalf("%s is %v %d:%d, want %v %d:%d", path, st.Mode(), sys.Uid, sys.Gid, mode, uid, gid)
	}
}

// load is hostidentity.Load of copyDir over the tree once the service
// account can no longer read the source: what root copied fills it.
func (r rootTree) load(copyDir string) hostidentity.Facts {
	r.t.Helper()
	if err := os.Remove(r.at(hostidentity.RootOnlyFiles()[0].Source)); err != nil && !os.IsNotExist(err) {
		r.t.Fatal(err)
	}
	return hostidentity.Load(os.DirFS(r.dir), copyDir)
}
