//go:build linux || darwin

package filelock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestIndependentDescriptorsAndIdempotentRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	release, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release() })
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if before.Mode().Perm() != 0600 {
		t.Fatalf("mode=%v", before.Mode())
	}
	if other, err := Acquire(path); !errors.Is(err, ErrBusy) || other != nil {
		t.Fatalf("second descriptor acquired held lock: %v", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := release(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("release replaced or removed lock inode: %v", err)
	}
	next, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	defer next()
	if err = release(); err != nil {
		t.Fatal(err)
	}
	if other, err := Acquire(path); !errors.Is(err, ErrBusy) || other != nil {
		t.Fatalf("old release unlocked new ownership: %v", err)
	}
}

func TestAcquireFileFailures(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{filepath.Join(root, "missing", "lock"), root} {
		release, err := Acquire(path)
		if err == nil || release != nil || errors.Is(err, ErrBusy) {
			t.Fatalf("file failure accepted or misclassified: %s %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Acquire created parent: %v", err)
	}
	// Failed opens leave the valid directory usable for later acquisitions.
	release, err := Acquire(filepath.Join(root, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err = release(); err != nil {
		t.Fatal(err)
	}
}

// TestFilelockProcessHelper runs only in an explicitly launched test child.
func TestFilelockProcessHelper(t *testing.T) {
	path := os.Getenv("GPUWORKS_FILELOCK_TEST_PATH")
	if path == "" {
		return
	}
	release, err := Acquire(path)
	if errors.Is(err, ErrBusy) {
		fmt.Println("busy")
		os.Exit(23)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(24)
	}
	fmt.Println("locked")
	var signal [1]byte
	_, _ = os.Stdin.Read(signal[:])
	if err = release(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(25)
	}
	os.Exit(0)
}

func lockChild(t *testing.T, path string) (*exec.Cmd, io.WriteCloser, *bufio.Reader) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFilelockProcessHelper$")
	cmd.Env = append(os.Environ(), "GPUWORKS_FILELOCK_TEST_PATH="+path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd, input, bufio.NewReader(stdout)
}

func TestProcessExclusionAndReleaseAfterExit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "process.lock")
	release, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release() })
	child, _, output := lockChild(t, path)
	line, err := output.ReadString('\n')
	if err != nil || line != "busy\n" {
		t.Fatalf("child did not reject parent lock: %q %v", line, err)
	}
	var exit *exec.ExitError
	if err = child.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("expected busy exit: %v", err)
	}
	if err = release(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"release", "kill"} {
		t.Run(mode, func(t *testing.T) {
			child, input, output := lockChild(t, path)
			line, err := output.ReadString('\n')
			if err != nil || line != "locked\n" {
				t.Fatalf("child acquisition failed: %q %v", line, err)
			}
			if other, err := Acquire(path); !errors.Is(err, ErrBusy) || other != nil {
				t.Fatalf("parent bypassed child lock: %v", err)
			}
			if mode == "kill" {
				if err = child.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				if err = child.Wait(); err == nil {
					t.Fatal("killed child exited successfully")
				}
			} else {
				if err = input.Close(); err != nil {
					t.Fatal(err)
				}
				if err = child.Wait(); err != nil {
					t.Fatal(err)
				}
			}
			next, err := Acquire(path)
			if err != nil {
				t.Fatalf("lock survived child %s: %v", mode, err)
			}
			if err = next(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A lock in a directory another account owns is not a way to reach another
// file: a symbolic or hard link at the lock's path is refused, and the file
// it names keeps its mode.
func TestAcquireRefusesALinkedLockFile(t *testing.T) {
	for name, plant := range map[string]func(string, string) error{"symbolic link": os.Symlink, "hard link": os.Link} {
		t.Run(name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "victim")
			if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			lock := filepath.Join(t.TempDir(), "db.runtime.lock")
			if err := plant(target, lock); err != nil {
				t.Fatal(err)
			}
			if release, err := Acquire(lock); err == nil {
				release()
				t.Fatal("locked through a linked file")
			}
			info, err := os.Stat(target)
			if err != nil || info.Mode().Perm() != 0o644 {
				t.Fatalf("the linked file changed: %v, %v", info.Mode(), err)
			}
		})
	}
}

// AcquireExisting excludes Acquire on the same file and creates nothing.
func TestAcquireExistingNeitherCreatesNorChangesTheFile(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.lock")
	if _, err := AcquireExisting(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing lock = %v, want ErrNotExist", err)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("AcquireExisting created the lock file")
	}
	path := filepath.Join(dir, "state.lock")
	if err := os.WriteFile(path, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	held, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireExisting(path); !errors.Is(err, ErrBusy) {
		t.Fatalf("held lock = %v, want ErrBusy", err)
	}
	_ = held()
	release, err := AcquireExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(path); !errors.Is(err, ErrBusy) {
		t.Fatalf("Acquire under AcquireExisting = %v, want ErrBusy", err)
	}
	_ = release()
	// Acquire secures the file it locks; AcquireExisting leaves the mode alone.
	other := filepath.Join(dir, "other.lock")
	if err := os.WriteFile(other, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	release, err = AcquireExisting(other)
	if err != nil {
		t.Fatal(err)
	}
	_ = release()
	info, err := os.Stat(other)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, %v", info.Mode(), err)
	}
	link := filepath.Join(dir, "link.lock")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireExisting(link); err == nil {
		t.Fatal("AcquireExisting followed a symbolic link")
	}
}

// A lock path that is a symbolic or hard link is never locked through by
// AcquireExisting: the open file is refused before flock, and the file it
// names keeps its mode and content.
func TestAcquireExistingRefusesALinkedLockFile(t *testing.T) {
	for name, plant := range map[string]func(string, string) error{"symbolic link": os.Symlink, "hard link": os.Link} {
		t.Run(name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "victim")
			if err := os.WriteFile(target, []byte("victim"), 0o644); err != nil {
				t.Fatal(err)
			}
			lock := filepath.Join(t.TempDir(), "gpuworks.db.runtime.lock")
			if err := plant(target, lock); err != nil {
				t.Fatal(err)
			}
			if release, err := AcquireExisting(lock); err == nil {
				_ = release()
				t.Fatal("locked through a linked file")
			}
			// Nothing holds the target: it was never flocked. (Acquire would
			// refuse a hard-linked target itself, so lock it directly.)
			f, err := os.Open(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatalf("the linked file was left locked: %v", err)
			}
			_ = f.Close()
			raw, err := os.ReadFile(target)
			info, statErr := os.Stat(target)
			if err != nil || statErr != nil || string(raw) != "victim" || info.Mode().Perm() != 0o644 {
				t.Fatalf("the linked file changed: %q %v, %v %v", raw, info.Mode(), err, statErr)
			}
		})
	}
}
