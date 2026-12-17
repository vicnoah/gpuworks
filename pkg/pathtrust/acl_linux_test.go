//go:build linux

package pathtrust

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// go test ./pkg/pathtrust/

// namedUserACL is a minimal ACL in the Linux POSIX ACL wire format with one
// named user (nobody), which is all it takes to be an extended ACL.
func namedUserACL() []byte {
	entries := []struct {
		tag, perm uint16
		id        uint32
	}{
		{1, 7, ^uint32(0)}, {2, 4, 65534}, {4, 5, ^uint32(0)}, {16, 5, ^uint32(0)}, {32, 5, ^uint32(0)},
	}
	data := make([]byte, 4+8*len(entries))
	binary.LittleEndian.PutUint32(data, 2)
	for i, e := range entries {
		off := 4 + 8*i
		binary.LittleEndian.PutUint16(data[off:], e.tag)
		binary.LittleEndian.PutUint16(data[off+2:], e.perm)
		binary.LittleEndian.PutUint32(data[off+4:], e.id)
	}
	return data
}

func setACL(t *testing.T, path, attribute string) {
	t.Helper()
	if err := unix.Setxattr(path, attribute, namedUserACL(), 0); err != nil {
		t.Fatalf("set %s on %s: %v", attribute, path, err)
	}
}

// Only whether the attribute exists counts; a missing attribute and a file
// system without ACL support are no ACL; any other error is undetermined
// and keeps the system call's error.
func TestAttributePresentTellsTheThreeOutcomes(t *testing.T) {
	for name, tc := range map[string]struct {
		err     error
		present bool
		fails   bool
	}{
		"present":            {present: true},
		"no attribute":       {err: unix.ENODATA},
		"no ACL support":     {err: unix.EOPNOTSUPP},
		"wrapped no support": {err: &os.PathError{Op: "getxattr", Err: unix.EOPNOTSUPP}},
		"permission denied":  {err: unix.EACCES, fails: true},
		"I/O error":          {err: unix.EIO, fails: true},
		"buffer too small":   {err: unix.ERANGE, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			var asked string
			present, err := attributePresent(func(attribute string) error { asked = attribute; return tc.err }, AccessAttribute)
			if present != tc.present || (err != nil) != tc.fails || asked != AccessAttribute {
				t.Fatalf("present %v, err %v, asked %q", present, err, asked)
			}
			var read *ReadError
			if tc.fails && (!errors.Is(err, tc.err) || !errors.As(err, &read) || read.Attribute != AccessAttribute) {
				t.Fatalf("err = %#v, want a ReadError of %s wrapping %v", err, AccessAttribute, tc.err)
			}
		})
	}
}

// A directory's default ACL counts as its access ACL does, and either one
// that cannot be read leaves the directory undetermined.
func TestDirectoryACLOnReadsBothAttributes(t *testing.T) {
	for name, tc := range map[string]struct {
		access, def error
		want        ACL
	}{
		"none":               {access: unix.ENODATA, def: unix.ENODATA, want: ACLNone},
		"no ACL support":     {access: unix.EOPNOTSUPP, def: unix.EOPNOTSUPP, want: ACLNone},
		"an access ACL":      {def: unix.ENODATA, want: ACLPresent},
		"a default ACL":      {access: unix.ENODATA, want: ACLPresent},
		"access unreadable":  {access: unix.EACCES, def: unix.ENODATA, want: ACLUnknown},
		"default unreadable": {access: unix.ENODATA, def: unix.EIO, want: ACLUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := directoryACLOn(func(attribute string) error {
				if attribute == DefaultAttribute {
					return tc.def
				}
				return tc.access
			})
			if got != tc.want || (err != nil) != (tc.want == ACLUnknown) {
				t.Fatalf("= %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// A file replaced between the two lstats is undetermined, whatever its
// attribute said; an attribute that cannot be read is too.
func TestFileACLWithRefusesAFileChangedWhileRead(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	reads := 0
	swapped := func(string) (fs.FileInfo, error) {
		reads++
		if reads == 1 {
			return os.Lstat(first)
		}
		return os.Lstat(second)
	}
	none := func(string, string) error { return unix.ENODATA }
	if got, err := fileACLWith(first, swapped, none); got != ACLUnknown || !errors.Is(err, ErrChanged) || reads != 2 {
		t.Fatalf("a file swapped between the reads = %v, %v after %d reads", got, err, reads)
	}
	// A file swapped between the reads is told as changed even when the
	// attribute read failed too (the name pointed at nothing for a moment).
	reads = 0
	if got, err := fileACLWith(first, swapped, func(string, string) error { return unix.ENOENT }); got != ACLUnknown || !errors.Is(err, ErrChanged) {
		t.Fatalf("a file swapped while its attribute could not be read = %v, %v", got, err)
	}
	if got, err := fileACLWith(first, os.Lstat, none); got != ACLNone || err != nil {
		t.Fatalf("an unchanged file without an ACL = %v, %v", got, err)
	}
	if got, err := fileACLWith(first, os.Lstat, func(string, string) error { return unix.EACCES }); got != ACLUnknown || !errors.Is(err, unix.EACCES) {
		t.Fatalf("an attribute that cannot be read = %v, %v", got, err)
	}
	if got, err := fileACLWith(first, os.Lstat, func(string, string) error { return nil }); got != ACLPresent || err != nil {
		t.Fatalf("an attribute that exists = %v, %v", got, err)
	}
}

// The checks read real extended attributes: a plain path has none, an
// ACL set on it is found, and what is not the expected kind of file is
// undetermined with a typed reason.
func TestRealACLsAreFoundAndOtherFilesAreUndetermined(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "gpuworks")
	if err := os.WriteFile(file, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	expect := func(what string, got ACL, err error, want ACL, wantErr error) {
		t.Helper()
		if got != want || (wantErr == nil) != (err == nil) || (wantErr != nil && !errors.Is(err, wantErr)) {
			t.Fatalf("%s = %v, %v; want %v, %v", what, got, err, want, wantErr)
		}
	}
	acl, err := FileACL(file)
	expect("a plain file", acl, err, ACLNone, nil)
	acl, err = DirectoryACLAt(dir)
	expect("a plain directory", acl, err, ACLNone, nil)

	link := filepath.Join(dir, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	acl, err = FileACL(link)
	expect("a link to a file", acl, err, ACLUnknown, ErrNotRegular)
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(dir, linked); err != nil {
		t.Fatal(err)
	}
	acl, err = DirectoryACLAt(linked)
	expect("a link to a directory", acl, err, ACLUnknown, ErrNotDirectory)
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	acl, err = FileACL(fifo)
	expect("a FIFO", acl, err, ACLUnknown, ErrNotRegular)
	acl, err = FileACL(dir)
	expect("a directory as a file", acl, err, ACLUnknown, ErrNotRegular)
	acl, err = DirectoryACLAt(file)
	expect("a file as a directory", acl, err, ACLUnknown, ErrNotDirectory)
	acl, err = FileACL(filepath.Join(dir, "missing"))
	expect("a missing file", acl, err, ACLUnknown, fs.ErrNotExist)
	acl, err = DirectoryACLAt(filepath.Join(dir, "missing"))
	expect("a missing directory", acl, err, ACLUnknown, fs.ErrNotExist)

	setACL(t, file, AccessAttribute)
	acl, err = FileACL(file)
	expect("a file with an access ACL", acl, err, ACLPresent, nil)
	opened, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	acl, err = AccessACL(opened)
	expect("the open file's access ACL", acl, err, ACLPresent, nil)
	acl, err = DirectoryACL(opened)
	expect("an open file as a directory", acl, err, ACLUnknown, ErrNotDirectory)

	for _, attribute := range []string{AccessAttribute, DefaultAttribute} {
		sub := filepath.Join(dir, "sub-"+filepath.Ext(attribute)[1:])
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		setACL(t, sub, attribute)
		acl, err = DirectoryACLAt(sub)
		expect("a directory with "+attribute, acl, err, ACLPresent, nil)
		f, err := os.Open(sub)
		if err != nil {
			t.Fatal(err)
		}
		acl, err = DirectoryACL(f)
		expect("the open directory with "+attribute, acl, err, ACLPresent, nil)
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := unix.Removexattr(sub, attribute); err != nil {
			t.Fatal(err)
		}
		acl, err = DirectoryACLAt(sub)
		expect("the directory once "+attribute+" is removed", acl, err, ACLNone, nil)
	}

	closed, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if acl, err := DirectoryACL(closed); acl != ACLUnknown || err == nil {
		t.Fatalf("a closed descriptor = %v, %v", acl, err)
	}
}
