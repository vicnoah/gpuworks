//go:build unix

package store

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// fileInfo is an Lstat result with the owner and mode a case needs.
type fileInfo struct {
	mode     os.FileMode
	uid, gid uint32
}

func (f fileInfo) Name() string       { return "x" }
func (f fileInfo) Size() int64        { return 0 }
func (f fileInfo) Mode() os.FileMode  { return f.mode }
func (f fileInfo) ModTime() time.Time { return time.Time{} }
func (f fileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fileInfo) Sys() any           { return &syscall.Stat_t{Uid: f.uid, Gid: f.gid} }

// Who runs the database process of a maintenance open (docs/adr/0107
// decision 4): its owner runs it as itself, root runs it as the owner, and
// nobody can have root start it for another account or as root through a
// directory that does not belong to the data directory's owner.
func TestMaintenanceAccount(t *testing.T) {
	const service, group, other = 990, 991, 1234
	dir := fileInfo{mode: os.ModeDir | 0o750, uid: service, gid: group}
	native := fileInfo{mode: os.ModeDir | 0o700, uid: service, gid: group}
	for _, tc := range []struct {
		name     string
		dataDir  fileInfo
		native   fileInfo
		euid     int
		want     *cluster.HelperAccount
		wantErr  bool
		ownerErr bool
	}{
		{name: "the owner runs it as itself", dataDir: dir, native: native, euid: service},
		{name: "root runs it as the owner with the directory's group", dataDir: dir, native: native, euid: 0, want: &cluster.HelperAccount{UID: service, GID: group}},
		{name: "another account is refused", dataDir: dir, native: native, euid: other, wantErr: true, ownerErr: true},
		{name: "a root-owned native directory in a service-owned data directory", dataDir: dir, native: fileInfo{mode: os.ModeDir | 0o700}, euid: 0, wantErr: true, ownerErr: true},
		{name: "a native directory of another account", dataDir: dir, native: fileInfo{mode: os.ModeDir | 0o700, uid: other}, euid: 0, wantErr: true, ownerErr: true},
		{name: "a root installation runs it as root", dataDir: fileInfo{mode: os.ModeDir | 0o750}, native: fileInfo{mode: os.ModeDir | 0o700}, euid: 0},
		{name: "a symbolic link", dataDir: dir, native: fileInfo{mode: os.ModeSymlink | 0o777, uid: service}, euid: 0, wantErr: true},
		{name: "a file", dataDir: dir, native: fileInfo{mode: 0o600, uid: service}, euid: 0, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := maintenanceAccount(tc.dataDir, tc.native, "/data/gpuworks.db.dqlite", tc.euid)
			var owner *DatabaseOwnerError
			switch {
			case tc.wantErr && err == nil:
				t.Fatalf("accepted, running as %+v", got)
			case !tc.wantErr && err != nil:
				t.Fatal(err)
			case tc.ownerErr != errors.As(err, &owner):
				t.Fatalf("err = %v, owner refusal %v", err, tc.ownerErr)
			case (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want):
				t.Fatalf("runs as %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The inspection takes the account from Lstat: a native directory that is a
// symbolic link is refused, never followed to another account's directory.
func TestInspectMaintenanceReplicaRefusesASymlinkedNativeDirectory(t *testing.T) {
	dir := t.TempDir()
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(dir, "gpuworks.db.dqlite")); err != nil {
		t.Fatal(err)
	}
	if as, err := inspectMaintenanceReplica(filepath.Join(dir, "gpuworks.db")); err == nil {
		t.Fatalf("followed a symbolic link, running as %+v", as)
	}
}

// A command run by another account than the owner is refused before it
// takes anything, even with the owner's lease free.
func TestInspectMaintenanceReplicaRefusesAnotherAccount(t *testing.T) {
	_, path := replicaDir(t)
	previous := effectiveUID
	effectiveUID = func() int { return os.Geteuid() + 4242 }
	t.Cleanup(func() { effectiveUID = previous })
	var owner *DatabaseOwnerError
	if _, err := inspectMaintenanceReplica(path); !errors.As(err, &owner) {
		t.Fatalf("another account = %v, want *DatabaseOwnerError", err)
	}
}
