//go:build linux || darwin

package pathtrust

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// go test ./pkg/pathtrust/

// fakeInfo is lstat's answer for a path with the given owner, group, mode
// and link count.
type fakeInfo struct {
	mode fs.FileMode
	stat *syscall.Stat_t
}

func (f fakeInfo) Name() string       { return "fake" }
func (f fakeInfo) Size() int64        { return 0 }
func (f fakeInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeInfo) Sys() any {
	if f.stat == nil {
		return nil
	}
	return f.stat
}

func dirInfo(uid, gid uint32, mode fs.FileMode) fakeInfo {
	return fakeInfo{mode: fs.ModeDir | mode, stat: &syscall.Stat_t{Uid: uid, Gid: gid, Nlink: 2}}
}

const (
	serviceUID = 990
	serviceGID = 991
	strangerID = 4242
)

// The two kinds of caller: an installer that runs as root or as the
// installing account and lets the service group write (the open-source
// selfinstall), and a step run on root's behalf that trusts root alone (a
// module running as a service account that checks the paths root will
// run).
var (
	installer = Trust{Owners: []int{0, serviceUID}, Groups: []int{0, serviceGID}}
	rootOnly  = Trust{Owners: []int{0}, Groups: []int{0}}
)

func TestDirectoryTellsWhoCanReplaceWhatItHolds(t *testing.T) {
	for name, tc := range map[string]struct {
		info                fs.FileInfo
		first               bool
		installer, rootOnly Kind
	}{
		"root 0755":                          {info: dirInfo(0, 0, 0o755), installer: Trusted, rootOnly: Trusted},
		"the installing account's":           {info: dirInfo(serviceUID, serviceGID, 0o755), installer: Trusted, rootOnly: NotOwned},
		"a stranger's":                       {info: dirInfo(strangerID, 0, 0o755), installer: NotOwned, rootOnly: NotOwned},
		"root group writes":                  {info: dirInfo(0, 0, 0o775), installer: Trusted, rootOnly: Trusted},
		"service group writes":               {info: dirInfo(0, serviceGID, 0o775), installer: Trusted, rootOnly: GroupWritable},
		"a stranger group writes":            {info: dirInfo(0, strangerID, 0o775), installer: GroupWritable, rootOnly: GroupWritable},
		"a stranger group reads only":        {info: dirInfo(0, strangerID, 0o755), installer: Trusted, rootOnly: Trusted},
		"everyone writes, sticky, above":     {info: dirInfo(0, 0, 0o777|fs.ModeSticky), installer: Trusted, rootOnly: Trusted},
		"everyone writes, sticky, first":     {info: dirInfo(0, 0, 0o777|fs.ModeSticky), first: true, installer: OtherWritable, rootOnly: OtherWritable},
		"everyone writes, no sticky":         {info: dirInfo(0, 0, 0o757), installer: OtherWritable, rootOnly: OtherWritable},
		"a symlink":                          {info: fakeInfo{mode: fs.ModeSymlink | 0o777, stat: &syscall.Stat_t{}}, installer: Symlink, rootOnly: Symlink},
		"a regular file":                     {info: fakeInfo{mode: 0o755, stat: &syscall.Stat_t{}}, installer: NotDirectory, rootOnly: NotDirectory},
		"no owner known":                     {info: fakeInfo{mode: fs.ModeDir | 0o755}, installer: Unknown, rootOnly: Unknown},
		"owner checked before a group write": {info: dirInfo(strangerID, strangerID, 0o777), installer: NotOwned, rootOnly: NotOwned},
	} {
		t.Run(name, func(t *testing.T) {
			if got := installer.Directory(tc.info, tc.first); got != tc.installer {
				t.Errorf("installer trust = %v, want %v", got, tc.installer)
			}
			if got := rootOnly.Directory(tc.info, tc.first); got != tc.rootOnly {
				t.Errorf("root-only trust = %v, want %v", got, tc.rootOnly)
			}
		})
	}
}

// oldInstallerRefuses is the per-directory test the installer ran before it
// used this package (trustedWriteParent): owner root or the current uid,
// group write only for root's group or the service group, everyone's write
// only above the first directory and with the sticky bit.
func oldInstallerRefuses(info fs.FileInfo, first bool, uid, group int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	owned := ok && (stat.Uid == 0 || int(stat.Uid) == uid)
	return !ok || !info.IsDir() || !owned ||
		(info.Mode().Perm()&0o020 != 0 && stat.Gid != 0 && int(stat.Gid) != group) ||
		(info.Mode().Perm()&0o002 != 0 && (first || info.Mode()&os.ModeSticky == 0))
}

// oldRootOnlyRefuses is the test a root-only caller ran on each directory
// above its installation (a symlink and a non-directory are refused before
// it): owner root, group write only for root's group, everyone's write only
// above the first directory and with the sticky bit.
func oldRootOnlyRefuses(info fs.FileInfo, first bool) bool {
	stat := info.Sys().(*syscall.Stat_t)
	return stat.Uid != 0 ||
		info.Mode().Perm()&0o020 != 0 && stat.Gid != 0 ||
		info.Mode().Perm()&0o002 != 0 && (first || info.Mode()&os.ModeSticky == 0)
}

// Over every owner, group, permission bit, sticky bit, file type and first
// flag, each caller's trust refuses exactly what its own check refused.
func TestDirectoryRefusesWhatBothCallersRefusedBefore(t *testing.T) {
	ids := []uint32{0, serviceUID, serviceGID, strangerID}
	types := []fs.FileMode{fs.ModeDir, fs.ModeSymlink, 0}
	checked := 0
	for _, uid := range ids {
		for _, gid := range ids {
			for perm := fs.FileMode(0); perm <= 0o777; perm++ {
				for _, sticky := range []fs.FileMode{0, fs.ModeSticky} {
					for _, typ := range types {
						for _, first := range []bool{false, true} {
							info := fakeInfo{mode: typ | perm | sticky, stat: &syscall.Stat_t{Uid: uid, Gid: gid}}
							want := oldInstallerRefuses(info, first, serviceUID, serviceGID)
							if got := installer.Directory(info, first) != Trusted; got != want {
								t.Fatalf("installer: uid %d gid %d mode %v first %v: refused %v, before %v", uid, gid, info.mode, first, got, want)
							}
							if typ == fs.ModeDir {
								want := oldRootOnlyRefuses(info, first)
								if got := rootOnly.Directory(info, first) != Trusted; got != want {
									t.Fatalf("root-only: uid %d gid %d mode %v first %v: refused %v, before %v", uid, gid, info.mode, first, got, want)
								}
							} else if rootOnly.Directory(info, first) == Trusted {
								t.Fatalf("root-only trusted a %v", typ)
							}
							checked++
						}
					}
				}
			}
		}
	}
	if checked != len(ids)*len(ids)*512*2*len(types)*2 {
		t.Fatalf("checked %d cases", checked)
	}
}

func TestOwnsOnlyTheTrustedOwners(t *testing.T) {
	for name, tc := range map[string]struct {
		info                fs.FileInfo
		installer, rootOnly bool
	}{
		"root":                     {info: dirInfo(0, 0, 0o755), installer: true, rootOnly: true},
		"the installing account":   {info: dirInfo(serviceUID, 0, 0o700), installer: true},
		"a stranger":               {info: dirInfo(strangerID, 0, 0o755)},
		"a platform without owner": {info: fakeInfo{mode: fs.ModeDir}},
	} {
		t.Run(name, func(t *testing.T) {
			if installer.Owns(tc.info) != tc.installer || rootOnly.Owns(tc.info) != tc.rootOnly {
				t.Fatalf("installer %v root-only %v", installer.Owns(tc.info), rootOnly.Owns(tc.info))
			}
		})
	}
}

// Chain walks from the directory up to the root and names the first
// directory not trusted; only the first may not be everyone's sticky one.
func TestChainNamesTheFirstDirectoryNotTrusted(t *testing.T) {
	tree := map[string]fs.FileInfo{
		"/":                   dirInfo(0, 0, 0o755),
		"/tmp":                dirInfo(0, 0, 0o777|fs.ModeSticky),
		"/tmp/gw":             dirInfo(serviceUID, serviceGID, 0o775),
		"/opt":                dirInfo(0, 0, 0o755),
		"/opt/gpuworks":       dirInfo(0, 0, 0o755),
		"/srv":                dirInfo(strangerID, 0, 0o755),
		"/srv/gpuworks":       dirInfo(0, 0, 0o755),
		"/opt/link":           fakeInfo{mode: fs.ModeSymlink | 0o777, stat: &syscall.Stat_t{}},
		"/opt/link/gpuworks":  dirInfo(0, 0, 0o755),
		"/opt/broken/missing": dirInfo(0, 0, 0o755),
	}
	lstat := func(path string) (fs.FileInfo, error) {
		if info, ok := tree[path]; ok {
			return info, nil
		}
		return nil, &fs.PathError{Op: "lstat", Path: path, Err: fs.ErrNotExist}
	}
	for name, tc := range map[string]struct {
		trust Trust
		dir   string
		want  Finding
	}{
		"a root tree":                        {trust: rootOnly, dir: "/opt/gpuworks", want: Finding{Kind: Trusted}},
		"the account's own directory":        {trust: installer, dir: "/tmp/gw", want: Finding{Kind: Trusted}},
		"the account's directory, root-only": {trust: rootOnly, dir: "/tmp/gw", want: Finding{Kind: NotOwned, Path: "/tmp/gw"}},
		"a sticky directory written into":    {trust: installer, dir: "/tmp", want: Finding{Kind: OtherWritable, Path: "/tmp"}},
		"a stranger's directory above":       {trust: installer, dir: "/srv/gpuworks", want: Finding{Kind: NotOwned, Path: "/srv"}},
		"a symlink above":                    {trust: rootOnly, dir: "/opt/link/gpuworks", want: Finding{Kind: Symlink, Path: "/opt/link"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tc.trust.Chain(tc.dir, lstat); got != tc.want {
				t.Fatalf("= %+v, want %+v", got, tc.want)
			}
		})
	}
	got := rootOnly.Chain("/opt/broken/missing", lstat)
	if got.Kind != Unknown || got.Path != "/opt/broken" || !errors.Is(got.Err, fs.ErrNotExist) {
		t.Fatalf("a directory above that cannot be read = %+v", got)
	}
}

// With no lstat given, Chain reads the real file system.
func TestChainReadsTheFileSystemByDefault(t *testing.T) {
	dir := t.TempDir()
	mine := Trust{Owners: []int{0, os.Getuid()}, Groups: []int{0, os.Getgid()}}
	if got := mine.Chain(filepath.Join(dir, "missing"), nil); got.Kind != Unknown || !errors.Is(got.Err, fs.ErrNotExist) {
		t.Fatalf("a missing directory = %+v", got)
	}
	if err := os.Chmod(dir, 0o757); err != nil {
		t.Fatal(err)
	}
	if got := mine.Chain(dir, nil); got.Kind != OtherWritable || got.Path != dir {
		t.Fatalf("a directory everyone writes = %+v", got)
	}
}

func TestLinkCount(t *testing.T) {
	if got := LinkCount(fakeInfo{stat: &syscall.Stat_t{Nlink: 3}}); got != 3 {
		t.Fatalf("three links = %d", got)
	}
	if got := LinkCount(fakeInfo{}); got != 1 {
		t.Fatalf("no link count known = %d", got)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "a")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := LinkCount(info); got != 2 {
		t.Fatalf("a real file with two names = %d", got)
	}
}

func TestNames(t *testing.T) {
	for kind, want := range map[Kind]string{Trusted: "trusted", Symlink: "symlink", NotDirectory: "not_directory", NotOwned: "not_owned",
		GroupWritable: "group_writable", OtherWritable: "other_writable", Unknown: "unknown", Kind(99): "unknown", Kind(-1): "unknown"} {
		if kind.String() != want {
			t.Errorf("Kind(%d) = %q, want %q", int(kind), kind.String(), want)
		}
	}
	for acl, want := range map[ACL]string{ACLNone: "none", ACLPresent: "present", ACLUnknown: "unknown", ACL(7): "unknown"} {
		if acl.String() != want {
			t.Errorf("ACL(%d) = %q, want %q", int(acl), acl.String(), want)
		}
	}
}
