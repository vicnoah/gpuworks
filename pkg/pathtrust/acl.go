package pathtrust

import "errors"

// ACL is what an ACL check found on a path. Only whether an extended ACL
// attribute exists counts, never what it grants: a minimal named entry is
// already an ACL.
type ACL int

const (
	// ACLNone: no extended ACL, or a file system without ACL support.
	ACLNone ACL = iota
	// ACLPresent: an extended access ACL, or a directory's default ACL.
	ACLPresent
	// ACLUnknown: the ACL could not be read, or the path is not what the
	// check needs; the error says which.
	ACLUnknown
)

var aclNames = [...]string{"none", "present", "unknown"}

// String is the outcome's lower_snake name.
func (a ACL) String() string {
	if a >= 0 && int(a) < len(aclNames) {
		return aclNames[a]
	}
	return "unknown"
}

// The reasons an ACL check returns ACLUnknown besides a failed read. A
// caller tells them apart with errors.Is.
var (
	// ErrNotDirectory: a directory check was given something else.
	ErrNotDirectory = errors.New("not a directory")
	// ErrNotRegular: a file check was given a symlink, a directory or a
	// special file.
	ErrNotRegular = errors.New("not a regular file")
	// ErrChanged: the path named another file after the attribute was read
	// than before.
	ErrChanged = errors.New("file changed during metadata inspection")
)

// ReadError is an extended attribute that could not be read for a reason
// other than its absence or the file system's lack of ACL support.
type ReadError struct {
	// Attribute is the attribute read, system.posix_acl_access or
	// system.posix_acl_default.
	Attribute string
	// Err is the system call's error.
	Err error
}

func (e *ReadError) Error() string { return "read " + e.Attribute + ": " + e.Err.Error() }

func (e *ReadError) Unwrap() error { return e.Err }

const (
	// AccessAttribute is the extended attribute holding the access ACL.
	AccessAttribute = "system.posix_acl_access"
	// DefaultAttribute is the extended attribute holding a directory's
	// default ACL, which new files in it inherit.
	DefaultAttribute = "system.posix_acl_default"
)
