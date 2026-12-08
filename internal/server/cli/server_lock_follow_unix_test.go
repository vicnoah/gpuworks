//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The data directory belongs to the service account and root takes its
// server lock: a lock file that is a symbolic link, or another name of a
// file, is refused, and the file it reaches keeps its owner and mode.
func TestServerLockRefusesALinkedLockFile(t *testing.T) {
	for name, plant := range map[string]func(lock, target string) error{
		"symbolic link": os.Symlink,
		"hard link":     os.Link,
	} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			target := filepath.Join(t.TempDir(), "victim")
			if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := plant(target, filepath.Join(data, serverLockFile)); err != nil {
				t.Fatal(err)
			}
			previous := lockEUID
			lockEUID = func() int { return 0 }
			t.Cleanup(func() { lockEUID = previous })
			if release, err := requireServerStopped(data); err == nil {
				release()
				t.Fatal("took a lock through a linked file")
			}
			if release, err := takeServerLock(data, 0); err == nil {
				release()
				t.Fatal("serve took a lock through a linked file")
			}
			after, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			if after.Mode() != before.Mode() || !sameOwner(before, after) {
				t.Fatalf("the linked file changed: %v -> %v", before.Mode(), after.Mode())
			}
			if raw, _ := os.ReadFile(target); string(raw) != "secret" {
				t.Fatalf("the linked file was written: %q", raw)
			}
		})
	}
}

// Root hands a lock file to the data directory's owner only when root owns
// it: a file that already belongs to another account is never chowned.
func TestHandOverLockOnlyFromRoot(t *testing.T) {
	for _, tc := range []struct {
		fileUID, fileGID, dirUID, dirGID uint32
		want                             bool
	}{
		{0, 0, 990, 991, true},
		{0, 991, 990, 991, true},
		{990, 991, 990, 991, false},
		{1234, 1234, 990, 991, false},
		{0, 0, 0, 0, false},
	} {
		if got := handOverLock(tc.fileUID, tc.fileGID, tc.dirUID, tc.dirGID); got != tc.want {
			t.Errorf("handOverLock(%+v) = %v", tc, got)
		}
	}
}

func sameOwner(a, b os.FileInfo) bool {
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	return okA && okB && sa.Uid == sb.Uid && sa.Gid == sb.Gid
}
