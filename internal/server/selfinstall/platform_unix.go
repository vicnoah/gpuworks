//go:build linux || darwin

package selfinstall

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// freeBytes reports the space available to unprivileged writers under path.
func freeBytes(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bsize) * st.Bavail, nil
}

// lockFile takes an exclusive, non-blocking lock. A false result with a nil
// error means another process holds it.
func lockFile(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	switch {
	case err == nil:
		return true, nil
	case err == syscall.EWOULDBLOCK, err == syscall.EAGAIN:
		return false, nil
	default:
		return false, fmt.Errorf("lock %s: %w", f.Name(), err)
	}
}

func unlockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

// processAlive reports whether pid names a running process. A process owned by
// another user is alive but not signalable, which the kernel reports as EPERM.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err != nil && err != syscall.EPERM {
		return false
	}
	return !exitedProcess(pid)
}

// signalProcess sends SIGTERM or SIGKILL to pid.
func signalProcess(pid int, sig string) error {
	switch sig {
	case "KILL":
		return syscall.Kill(pid, syscall.SIGKILL)
	default:
		return syscall.Kill(pid, syscall.SIGTERM)
	}
}

// ownLikeParent gives a file a privileged run creates the owner of the
// directory it is in, so that the service account can finish what root left
// half done (docs/adr/0108 decision 7). withGroup also takes the directory's
// group; without it a file policy decides the group. Unprivileged runs create
// files as themselves and change nothing.
func ownLikeParent(f *os.File, withGroup bool) error {
	if os.Geteuid() != 0 {
		return nil
	}
	info, err := os.Stat(filepath.Dir(f.Name()))
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot read the owner of %s", filepath.Dir(f.Name()))
	}
	gid := -1
	if withGroup {
		gid = int(st.Gid)
	}
	return f.Chown(int(st.Uid), gid)
}

// ownPathLikeParent is ownLikeParent for a directory a run just created.
func ownPathLikeParent(path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot read the owner of %s", filepath.Dir(path))
	}
	return os.Lchown(path, int(st.Uid), int(st.Gid))
}
