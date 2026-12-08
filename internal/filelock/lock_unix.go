//go:build linux || darwin

package filelock

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
)

// Acquire takes an exclusive nonblocking lock. The caller creates the parent
// directory. The lock file stays in place after release so all contenders keep
// using the same inode. Closing the descriptor, including on process exit,
// releases ownership; the returned release function is safe to call repeatedly.
func Acquire(path string) (func() error, error) {
	// The directory may belong to another account than the one taking the
	// lock (root maintaining a service account's data): never follow a link
	// it planted, and never lock, or chmod below, a file that is also
	// another name for something else.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	if err := CheckPlainFile(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			err = ErrBusy
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("secure lock %s: %w", path, err)
	}
	var once sync.Once
	var closeErr error
	return func() error { once.Do(func() { closeErr = f.Close() }); return closeErr }, nil
}

// ErrNotPlainFile is a lock file that is not a regular file with a single
// name.
var ErrNotPlainFile = errors.New("lock file must be a regular file with one link")

// CheckPlainFile refuses an open lock file that is not a regular file, or
// that has another name: changing its mode or owner would change that other
// file's.
func CheckPlainFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || st.Nlink != 1 {
		return ErrNotPlainFile
	}
	return nil
}

// AcquireExisting is Acquire for a lock file that must already exist. It
// neither creates the file nor changes its mode, so a privileged caller cannot
// leave behind a lock file its owner can no longer open. A missing file is
// reported as os.ErrNotExist.
func AcquireExisting(path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	// A link planted at the lock's path is never locked through, and the
	// file it names is left as it was.
	if err := CheckPlainFile(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			err = ErrBusy
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	var once sync.Once
	var closeErr error
	return func() error { once.Do(func() { closeErr = f.Close() }); return closeErr }, nil
}
