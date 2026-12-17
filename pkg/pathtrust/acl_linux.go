//go:build linux

package pathtrust

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// attributePresent reads whether attribute exists through get. ENODATA (no
// such attribute) and EOPNOTSUPP (no ACL support) are no ACL; any other
// error leaves it undetermined.
func attributePresent(get func(attribute string) error, attribute string) (bool, error) {
	err := get(attribute)
	if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.EOPNOTSUPP) {
		return false, nil
	}
	if err != nil {
		return false, &ReadError{Attribute: attribute, Err: err}
	}
	return true, nil
}

// directoryACLOn is a directory's access and default ACL read through get,
// the access ACL first.
func directoryACLOn(get func(attribute string) error) (ACL, error) {
	for _, attribute := range []string{AccessAttribute, DefaultAttribute} {
		present, err := attributePresent(get, attribute)
		switch {
		case err != nil:
			return ACLUnknown, err
		case present:
			return ACLPresent, nil
		}
	}
	return ACLNone, nil
}

func fgetxattr(fd int) func(attribute string) error {
	return func(attribute string) error {
		_, err := unix.Fgetxattr(fd, attribute, nil)
		return err
	}
}

// DirectoryACL is the access and default ACL of the open directory f. A
// default ACL counts: files created in the directory inherit it. f must be
// a directory (ErrNotDirectory); a failed stat is returned as it is.
func DirectoryACL(f *os.File) (ACL, error) {
	info, err := f.Stat()
	if err != nil {
		return ACLUnknown, err
	}
	if !info.IsDir() {
		return ACLUnknown, ErrNotDirectory
	}
	return directoryACLOn(fgetxattr(int(f.Fd())))
}

// DirectoryACLAt is DirectoryACL of the directory at path, opened without
// following a symbolic link: a link is ErrNotDirectory.
func DirectoryACLAt(path string) (ACL, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return ACLUnknown, ErrNotDirectory
	}
	if err != nil {
		return ACLUnknown, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	defer unix.Close(fd)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return ACLUnknown, &fs.PathError{Op: "fstat", Path: path, Err: err}
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return ACLUnknown, ErrNotDirectory
	}
	return directoryACLOn(fgetxattr(fd))
}

// AccessACL is the access ACL of the open file f, whatever its type.
func AccessACL(f *os.File) (ACL, error) {
	present, err := attributePresent(fgetxattr(int(f.Fd())), AccessAttribute)
	switch {
	case err != nil:
		return ACLUnknown, err
	case present:
		return ACLPresent, nil
	}
	return ACLNone, nil
}

// FileACL is the access ACL of the regular file at path, read without
// opening it: lstat, the attribute without following a link, lstat again,
// and the same regular file both times (ErrNotRegular, ErrChanged). A
// failed lstat is returned as it is.
func FileACL(path string) (ACL, error) {
	return fileACLWith(path, os.Lstat, func(path, attribute string) error {
		_, err := unix.Lgetxattr(path, attribute, nil)
		return err
	})
}

// fileACLWith is FileACL with its lstat and lgetxattr given, so that a test
// can change the file between the reads.
func fileACLWith(path string, lstat func(string) (fs.FileInfo, error), lgetxattr func(path, attribute string) error) (ACL, error) {
	before, err := lstat(path)
	if err != nil {
		return ACLUnknown, err
	}
	if !before.Mode().IsRegular() {
		return ACLUnknown, ErrNotRegular
	}
	present, aclErr := attributePresent(func(attribute string) error { return lgetxattr(path, attribute) }, AccessAttribute)
	after, err := lstat(path)
	if err != nil {
		return ACLUnknown, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return ACLUnknown, ErrChanged
	}
	switch {
	case aclErr != nil:
		return ACLUnknown, aclErr
	case present:
		return ACLPresent, nil
	}
	return ACLNone, nil
}
