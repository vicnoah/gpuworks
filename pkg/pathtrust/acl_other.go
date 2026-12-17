//go:build !linux

package pathtrust

import "os"

// The ACL checks read Linux POSIX ACLs. Elsewhere they find none: the
// installation's owner and mode policy is what protects a path there.

// DirectoryACL finds no ACL outside Linux.
func DirectoryACL(*os.File) (ACL, error) { return ACLNone, nil }

// DirectoryACLAt finds no ACL outside Linux.
func DirectoryACLAt(string) (ACL, error) { return ACLNone, nil }

// AccessACL finds no ACL outside Linux.
func AccessACL(*os.File) (ACL, error) { return ACLNone, nil }

// FileACL finds no ACL outside Linux.
func FileACL(string) (ACL, error) { return ACLNone, nil }
