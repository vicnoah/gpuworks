// Package pathtrust holds the checks a privileged step runs before it
// relies on a path: whether a directory, or any directory above it, lets
// someone other than a trusted owner replace what it holds, and whether a
// POSIX ACL grants access beyond the mode bits.
//
// Every answer is typed. A caller tells an untrusted owner from a group
// writer, and an ACL that is there from one that could not be read,
// without reading error text. Who is trusted is the caller's to say
// (Trust): an installer that runs as root or as the installing account
// trusts both, a step run on behalf of root trusts root alone.
//
// The package depends only on the standard library and
// golang.org/x/sys/unix, so modules built outside this repository use the
// same checks instead of copying them.
package pathtrust

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// Trust is whom a privileged step trusts with a directory it relies on.
type Trust struct {
	// Owners are the uids a trusted directory may belong to.
	Owners []int
	// Groups are the gids that may hold group write on a trusted
	// directory. A directory whose group cannot write needs no entry.
	Groups []int
}

// Kind is what a directory check found.
type Kind int

const (
	// Trusted: only a trusted owner or group can change the directory.
	Trusted Kind = iota
	// Symlink: the path is a symbolic link, which its own directory's
	// writers could point elsewhere.
	Symlink
	// NotDirectory: the path is something other than a directory.
	NotDirectory
	// NotOwned: the directory belongs to a uid outside Trust.Owners.
	NotOwned
	// GroupWritable: a group outside Trust.Groups can write it.
	GroupWritable
	// OtherWritable: everyone can write it, and it is the directory the
	// step writes into or has no sticky bit.
	OtherWritable
	// Unknown: the path could not be read, or the platform does not say
	// who owns it.
	Unknown
)

var kindNames = [...]string{"trusted", "symlink", "not_directory", "not_owned", "group_writable", "other_writable", "unknown"}

// String is the kind's lower_snake name.
func (k Kind) String() string {
	if k >= 0 && int(k) < len(kindNames) {
		return kindNames[k]
	}
	return "unknown"
}

// Owns reports whether info, from lstat or stat, belongs to one of
// t.Owners. It is false where the platform does not say who owns a file.
func (t Trust) Owns(info fs.FileInfo) bool {
	uid, _, _, ok := owner(info)
	return ok && slices.Contains(t.Owners, uid)
}

// Directory checks one directory, info from lstat. first is the directory
// the step writes into: a directory everyone can write is trusted only
// above it, and only with the sticky bit (as /tmp has), which keeps others
// from renaming or removing what they do not own.
func (t Trust) Directory(info fs.FileInfo, first bool) Kind {
	uid, gid, _, ok := owner(info)
	perm := info.Mode().Perm()
	switch {
	case !ok:
		return Unknown
	case info.Mode()&fs.ModeSymlink != 0:
		return Symlink
	case !info.IsDir():
		return NotDirectory
	case !slices.Contains(t.Owners, uid):
		return NotOwned
	case perm&0o020 != 0 && !slices.Contains(t.Groups, gid):
		return GroupWritable
	case perm&0o002 != 0 && (first || info.Mode()&fs.ModeSticky == 0):
		return OtherWritable
	}
	return Trusted
}

// Finding is the first directory Chain did not trust.
type Finding struct {
	// Kind is Trusted when every directory was trusted.
	Kind Kind
	// Path is the directory found, empty when Kind is Trusted.
	Path string
	// Err is lstat's error when the directory could not be read.
	Err error
}

// Chain checks dir and every directory above it, up to the root, with
// Directory: dir is the first. It reads each with lstat, os.Lstat when
// lstat is nil, and returns the first directory not trusted. Chain only
// reads metadata; a step that then opens a directory checks it is the
// same one it read (os.SameFile).
func (t Trust) Chain(dir string, lstat func(string) (fs.FileInfo, error)) Finding {
	if lstat == nil {
		lstat = os.Lstat
	}
	for current := dir; ; current = filepath.Dir(current) {
		info, err := lstat(current)
		if err != nil {
			return Finding{Kind: Unknown, Path: current, Err: err}
		}
		if kind := t.Directory(info, current == dir); kind != Trusted {
			return Finding{Kind: kind, Path: current}
		}
		if current == filepath.Dir(current) {
			return Finding{Kind: Trusted}
		}
	}
}

// LinkCount is a file's hard link count, or 1 where the platform does not
// say. A file with more than one link can be changed through a name the
// caller never checked.
func LinkCount(info fs.FileInfo) uint64 {
	if _, _, links, ok := owner(info); ok {
		return links
	}
	return 1
}
