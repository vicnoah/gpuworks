//go:build unix

package store

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// maintenanceAccount decides who runs the database process of a maintenance
// open, from Lstat results of the data directory and of the native directory
// at nativePath (docs/adr/0107 decision 4):
//
//   - the native directory must be a real directory, not a symbolic link;
//   - it must belong to the data directory's owner: the owner of the data
//     directory cannot have root start the process as another account, or
//     as root, by swapping in a directory that belongs to it;
//   - its owner runs the process as itself (nil);
//   - root runs it as the owner, with the directory's group;
//   - anyone else is refused.
func maintenanceAccount(dataDir, native os.FileInfo, nativePath string, euid int) (*cluster.HelperAccount, error) {
	if native.Mode()&os.ModeSymlink != 0 || !native.IsDir() {
		return nil, fmt.Errorf("native database %s must be a directory, not a symbolic link or a file", nativePath)
	}
	nat, ok := native.Sys().(*syscall.Stat_t)
	data, okData := dataDir.Sys().(*syscall.Stat_t)
	if !ok || !okData {
		return nil, fmt.Errorf("cannot read the owner of %s", nativePath)
	}
	if nat.Uid != data.Uid {
		return nil, &DatabaseOwnerError{Dir: nativePath, Owner: nat.Uid, DataOwner: data.Uid, User: euid}
	}
	switch {
	case euid >= 0 && uint32(euid) == nat.Uid:
		return nil, nil
	case euid == 0:
		return &cluster.HelperAccount{UID: nat.Uid, GID: nat.Gid}, nil
	default:
		return nil, &DatabaseOwnerError{Dir: nativePath, Owner: nat.Uid, DataOwner: data.Uid, User: euid}
	}
}

// createLockLikeDataDir creates the lock file at path when root runs a
// maintenance command and it does not exist yet, and gives it the data
// directory's owner: a lock file left behind by root would keep the service
// account's serve from ever taking the lease. The file is permanent, as
// every runtime lock file is. Anyone else leaves creating it to the lock.
func createLockLikeDataDir(path, dataDir string) error {
	if effectiveUID() != 0 {
		return nil
	}
	if _, err := os.Lstat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
		return err
	}
	info, err := os.Stat(dataDir)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot read the owner of %s", dataDir)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(f.Chown(int(owner.Uid), int(owner.Gid)), f.Close())
}
