//go:build linux

package securefile

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"

	"gpuworks.ai/gpuworks/pkg/pathtrust"
)

const accessACL = pathtrust.AccessAttribute

// aclError is the error text this package has always given for an ACL check
// pathtrust could not complete on name; an error pathtrust does not type is
// returned as it is.
func aclError(name string, err error) error {
	var read *pathtrust.ReadError
	if errors.As(err, &read) {
		return fmt.Errorf("inspect %s ACL: %w", name, read.Err)
	}
	return err
}

func removeAccessACL(f *os.File) error {
	acl, err := pathtrust.AccessACL(f)
	if err != nil || acl != pathtrust.ACLPresent {
		return aclError(f.Name(), err)
	}
	// chmod changes the ACL mask, not just the owning group's permissions.
	// Revoke named-user access before removal, then reaffirm private mode in
	// case removing the ACL changes how group_obj permissions are represented.
	if err := f.Chmod(OwnerMode); err != nil {
		return fmt.Errorf("revoke extended ACL on %s: %w", f.Name(), err)
	}
	if err := unix.Fremovexattr(int(f.Fd()), accessACL); err != nil && !errors.Is(err, unix.ENODATA) {
		return fmt.Errorf("remove extended ACL on %s: %w", f.Name(), err)
	}
	if err := f.Chmod(OwnerMode); err != nil {
		return err
	}
	if acl, err := pathtrust.AccessACL(f); err != nil {
		return aclError(f.Name(), err)
	} else if acl == pathtrust.ACLPresent {
		return fmt.Errorf("extended ACL remains on %s", f.Name())
	}
	return nil
}

// CheckDirectoryACL rejects extended access and inherited default ACLs. It
// never changes a parent directory: native SQLite sidecars and privileged
// temporary files must not inherit grants to users outside the trusted group.
func CheckDirectoryACL(f *os.File) error {
	acl, err := pathtrust.DirectoryACL(f)
	switch {
	case errors.Is(err, pathtrust.ErrNotDirectory):
		return fmt.Errorf("check ACL %s: expected a directory", f.Name())
	case err != nil:
		return aclError(f.Name(), err)
	case acl == pathtrust.ACLPresent:
		return fmt.Errorf("directory %s has an extended access or default ACL; have its owner remove unexpected ACL grants before retrying", f.Name())
	}
	return nil
}

// CheckFileACL inspects permission metadata without opening file contents. It
// guards recursive group chmod against reactivating a masked named-user ACL;
// Policy.Apply remains responsible for descriptor-based permission changes.
func CheckFileACL(path string) error {
	acl, err := pathtrust.FileACL(path)
	switch {
	case errors.Is(err, pathtrust.ErrNotRegular):
		return fmt.Errorf("check ACL %s: expected a regular file, not a symlink or special file", path)
	case errors.Is(err, pathtrust.ErrChanged):
		return fmt.Errorf("check ACL %s: file changed during metadata inspection", path)
	case err != nil:
		return aclError(path, err)
	case acl == pathtrust.ACLPresent:
		return fmt.Errorf("file %s has an extended access ACL; have its owner remove unexpected ACL grants before retrying", path)
	}
	return nil
}
