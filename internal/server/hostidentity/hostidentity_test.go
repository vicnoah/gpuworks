package hostidentity

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"gpuworks.ai/gpuworks/internal/hwident"
)

const (
	sysUUID   = "4C4C4544-0042-3510-8051-B4C04F4E3432"
	machineID = "0123456789ABCDEF0123456789abcdef"
	rootFS    = "2f9c1e0a-6b7d-4e8f-9a1b-3c5d7e9f0a2b"
)

// host is a Linux root file system with every fact readable and the root
// file system on /dev/sda2.
func host() fstest.MapFS {
	return fstest.MapFS{
		pathSystemUUID:  {Data: []byte(sysUUID + "\n")},
		pathBoardSerial: {Data: []byte("  PF2ABC9X  \n")},
		pathMachineID:   {Data: []byte(machineID + "\n")},
		pathMountInfo: {Data: []byte("22 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw\n" +
			"30 22 0:26 / /run rw - tmpfs tmpfs rw\n")},
		pathByUUID + "/" + rootFS:  {Data: []byte("../../sda2"), Mode: fs.ModeSymlink},
		pathByUUID + "/1111-2222":  {Data: []byte("../../sda1"), Mode: fs.ModeSymlink},
		pathSysBlock + "/sda2/dev": {Data: []byte("8:2\n")},
		pathSysBlock + "/sda1/dev": {Data: []byte("8:1\n")},
	}
}

// Every fact is read and normalized: UUIDs and the machine id lower-cased,
// the serial trimmed with its case kept, the root file system found by its
// device.
func TestReadNormalizesEveryFact(t *testing.T) {
	got := Read(host())
	want := Facts{V: 1, SystemUUID: strings.ToLower(sysUUID), BoardSerial: "PF2ABC9X",
		MachineID: strings.ToLower(machineID), RootFSUUID: rootFS}
	if got != want {
		t.Fatalf("Read = %+v\nwant %+v", got, want)
	}
}

// Placeholders, all-zero or all-F values, values not of their kind's form
// and unreadable files are unknown, never guessed.
func TestReadLeavesPlaceholdersAndMissingFilesUnknown(t *testing.T) {
	fsys := host()
	fsys[pathSystemUUID] = &fstest.MapFile{Data: []byte("03000200-0400-0500-0006-000700080009\n")}
	fsys[pathBoardSerial] = &fstest.MapFile{Data: []byte("To Be Filled By O.E.M.\n")}
	fsys[pathMachineID] = &fstest.MapFile{Data: []byte("00000000000000000000000000000000\n")}
	delete(fsys, pathMountInfo)
	if got := Read(fsys); got != (Facts{V: 1}) {
		t.Fatalf("placeholders read as %+v", got)
	}
	for _, c := range []struct{ kind, raw string }{
		{hwident.KindBoardSerial, "FFFF-FFFF"},
		{hwident.KindBoardSerial, "PF2\x01ABC"},
		{hwident.KindBoardSerial, strings.Repeat("x", maxValue+1)},
		{hwident.KindBoardSerial, "序列号12345678"},
		{hwident.KindMachineID, "abc"},
		{hwident.KindMachineID, "0123456789abcdef0123456789abcdeg"},
		{hwident.KindRootFS, "a/b"},
	} {
		if got := Normalize(c.kind, c.raw); got != "" {
			t.Errorf("Normalize(%s, %q) = %q", c.kind, c.raw, got)
		}
	}
	if got := Read(fstest.MapFS{}); got != (Facts{V: 1}) {
		t.Fatalf("empty host = %+v", got)
	}
}

// The root file system is matched by major:minor when the mount source is
// not a device path; an overlay root has no UUID.
func TestRootFSUUIDByNumberAndOverlay(t *testing.T) {
	fsys := host()
	fsys[pathMountInfo] = &fstest.MapFile{Data: []byte("22 1 8:2 / / rw - ext4 /dev/root rw\n")}
	if got := Read(fsys).RootFSUUID; got != rootFS {
		t.Fatalf("by number = %q", got)
	}
	fsys[pathMountInfo] = &fstest.MapFile{Data: []byte("22 1 0:45 / / rw - overlay overlay rw\n")}
	if got := Read(fsys).RootFSUUID; got != "" {
		t.Fatalf("overlay root = %q", got)
	}
}

// deniedFS is a host whose root-only files the service account may not
// open, as the kernel answers it: the files exist and opening them fails
// with a permission error. broken files open but fail when read.
type deniedFS struct {
	fstest.MapFS
	denied map[string]bool
	broken map[string]bool
}

func (d deniedFS) Open(name string) (fs.File, error) {
	if d.denied[name] {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	f, err := d.MapFS.Open(name)
	if err != nil || !d.broken[name] {
		return f, err
	}
	return brokenFile{f}, nil
}

type brokenFile struct{ fs.File }

func (brokenFile) Read([]byte) (int, error) { return 0, errors.New("input/output error") }

// unprivileged is host() as the service account sees it: the DMI files are
// there but root-only, RunDir and the unit's copy directory are root's with
// mode 0755, and copies holds root's copies by path.
func unprivileged(copies map[string]string) deniedFS {
	fsys := host()
	rootDirs(fsys)
	for name, data := range copies {
		fsys[relative(name)] = rootFile(data)
	}
	return deniedFS{MapFS: fsys, denied: map[string]bool{pathSystemUUID: true, pathBoardSerial: true}}
}

// serviceUID owns what the service account made.
const serviceUID = 65534

// rootFile is a file root put in RunDir: owned by root, mode 0440.
func rootFile(data string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte(data), Mode: 0o440, Sys: ownedBy(0)}
}

// rootDirs adds RunDir and the unit's copy directory to fsys as the
// drop-in leaves them: owned by root, mode 0755.
func rootDirs(fsys fstest.MapFS) {
	for _, dir := range []string{RunDir, copyDir} {
		fsys[relative(dir)] = &fstest.MapFile{Mode: fs.ModeDir | 0o755, Sys: ownedBy(0)}
	}
}

const (
	copyDir      = "/run/gpuworks/host-identity.gpuworks.service"
	copiedUUID   = copyDir + "/product_uuid"
	copiedSerial = copyDir + "/board_serial"
	legacyName   = "/run/gpuworks/host-identity.json"
	legacyFacts  = `{"v":1,"system_uuid":"6a3b1c2d-4e5f-6071-8293-a4b5c6d7e8f9","board_serial":"FROMROOT1","machine_id":"ffffffffffffffffffffffffffffffee","root_fs_uuid":"dead-beef"}` + "\n"
)

// Root's copies are at fixed names beside each other, one per root-only
// source, and the sources are exactly the files Read reads.
func TestRootOnlyFilesAreTheDMIFilesReadDirectly(t *testing.T) {
	want := []RootOnlyFile{
		{Source: "/sys/class/dmi/id/product_uuid", Name: "product_uuid"},
		{Source: "/sys/class/dmi/id/board_serial", Name: "board_serial"},
	}
	if got := RootOnlyFiles(); !slices.Equal(got, want) {
		t.Fatalf("RootOnlyFiles = %+v", got)
	}
	if relative(want[0].Source) != pathSystemUUID || relative(want[1].Source) != pathBoardSerial || LegacyFile != legacyName {
		t.Fatal("the copies are not of the files Read reads")
	}
}

// Each unit has its own copy directory, directly in RunDir; the core's
// drop-in writes gpuworks.service's out and passes it in CopyDirEnv. A value
// that is not such a directory, empty included, falls back to the core
// unit's.
func TestCopyDirFrom(t *testing.T) {
	if CopyDirOf("gpuworks.service") != DefaultCopyDir || DefaultCopyDir != copyDir {
		t.Fatalf("the core unit's copy directory is %s, default %s", CopyDirOf("gpuworks.service"), DefaultCopyDir)
	}
	for value, want := range map[string]string{
		"/run/gpuworks/host-identity.gpuworks.service":    DefaultCopyDir,
		"/run/gpuworks/host-identity.acme.service":        "/run/gpuworks/host-identity.acme.service",
		`/run/gpuworks/host-identity.acme@a\x2db.service`: `/run/gpuworks/host-identity.acme@a\x2db.service`,
		"":                               DefaultCopyDir,
		"/run/gpuworks/host-identity.":   DefaultCopyDir,
		"/run/gpuworks/host-identity":    DefaultCopyDir,
		"/run/gpuworks/host-identity./x": DefaultCopyDir,
		"/run/gpuworks/host-identity.a/../../../etc":     DefaultCopyDir,
		"/run/gpuworks/host-identity.a\x00b":             DefaultCopyDir,
		"/tmp/host-identity.acme.service":                DefaultCopyDir,
		"run/gpuworks/host-identity.acme.service":        DefaultCopyDir,
		"/run/gpuworks/other/host-identity.acme.service": DefaultCopyDir,
	} {
		if got := CopyDirFrom(value); got != want {
			t.Errorf("CopyDirFrom(%q) = %q, want %q", value, got, want)
		}
	}
}

// Load reads only the copy directory it is given: another unit's copies
// beside it fill nothing, and copies outside RunDir are not root's to
// vouch for.
func TestLoadReadsOnlyItsUnitsCopyDirectory(t *testing.T) {
	const other = "/run/gpuworks/host-identity.acme.service"
	fsys := unprivileged(nil)
	fsys.MapFS[relative(other)] = &fstest.MapFile{Mode: fs.ModeDir | 0o755, Sys: ownedBy(0)}
	fsys.MapFS[relative(other)+"/product_uuid"] = rootFile(sysUUID + "\n")
	if got := Load(fsys, copyDir); got != Read(unprivileged(nil)) {
		t.Fatalf("Load of the core unit read another unit's copies: %+v", got)
	}
	if got := Load(fsys, other); got.SystemUUID != strings.ToLower(sysUUID) || got.BoardSerial != "" {
		t.Fatalf("Load of the other unit = %+v", got)
	}
	outside := unprivileged(nil)
	outside.MapFS["srv"] = &fstest.MapFile{Mode: fs.ModeDir | 0o755, Sys: ownedBy(0)}
	outside.MapFS["srv/product_uuid"] = rootFile(sysUUID + "\n")
	if got := Load(outside, "/srv"); got != Read(unprivileged(nil)) {
		t.Fatalf("Load outside RunDir = %+v", got)
	}
}

// An unprivileged server cannot open the DMI files: root's copies, as the
// kernel gives them (a trailing line break, the case firmware wrote),
// fill exactly those two gaps and are normalized as a direct read is.
func TestLoadFillsTheRootOnlyGapsFromTheCopies(t *testing.T) {
	fsys := unprivileged(map[string]string{copiedUUID: sysUUID + "\n", copiedSerial: "  PF2ABC9X  \n"})
	if direct := Read(fsys); direct.SystemUUID != "" || direct.BoardSerial != "" {
		t.Fatalf("the fixture lets the service read the DMI files: %+v", direct)
	}
	if got := Load(fsys, copyDir); got != Read(host()) {
		t.Fatalf("Load = %+v\nwant %+v", got, Read(host()))
	}
}

// A missing copy (no DMI on this hardware, or the root step did not run)
// leaves only its own fact unknown; an unreadable, oversized or
// placeholder copy is as good as missing.
func TestLoadLeavesAFactWithoutAUsableCopyUnknown(t *testing.T) {
	want := Read(host())
	want.BoardSerial = ""
	for name, fsys := range map[string]deniedFS{
		"missing":     unprivileged(map[string]string{copiedUUID: sysUUID + "\n"}),
		"placeholder": unprivileged(map[string]string{copiedUUID: sysUUID + "\n", copiedSerial: "Default string\n"}),
		"oversized":   unprivileged(map[string]string{copiedUUID: sysUUID + "\n", copiedSerial: strings.Repeat("A", 2*maxValue+1)}),
	} {
		if got := Load(fsys, copyDir); got != want {
			t.Errorf("%s: Load = %+v\nwant %+v", name, got, want)
		}
	}
	broken := unprivileged(map[string]string{copiedUUID: sysUUID + "\n", copiedSerial: "PF2ABC9X\n"})
	broken.broken = map[string]bool{relative(copiedSerial): true}
	if got := Load(broken, copyDir); got != want {
		t.Errorf("read error: Load = %+v\nwant %+v", got, want)
	}
	none := unprivileged(nil)
	want.SystemUUID = ""
	if got := Load(none, copyDir); got != want {
		t.Errorf("no copies: Load = %+v\nwant %+v", got, want)
	}
}

// A value read directly wins over a copy, and the machine id and root
// file system come only from direct reads, even when they are unknown.
func TestLoadNeverOverridesDirectReads(t *testing.T) {
	fsys := host()
	delete(fsys, pathBoardSerial)
	delete(fsys, pathMachineID)
	delete(fsys, pathMountInfo)
	rootDirs(fsys)
	fsys[relative(copiedUUID)] = rootFile("6a3b1c2d-4e5f-6071-8293-a4b5c6d7e8f9\n")
	fsys[relative(copiedSerial)] = rootFile("FROMROOT1\n")
	fsys[relative(legacyName)] = rootFile(legacyFacts)
	got := Load(fsys, copyDir)
	want := Facts{V: 1, SystemUUID: strings.ToLower(sysUUID), BoardSerial: "FROMROOT1"}
	if got != want {
		t.Fatalf("Load = %+v\nwant %+v", got, want)
	}
}

// An installation whose drop-in is still an earlier release's has no
// copies, only the facts file that drop-in writes: it fills the two gaps,
// and a copy, where there is one, wins over it.
func TestLoadReadsTheEarlierReleasesFileAfterTheCopies(t *testing.T) {
	fsys := unprivileged(nil)
	fsys.MapFS[relative(legacyName)] = rootFile(legacyFacts)
	want := Facts{V: 1, SystemUUID: "6a3b1c2d-4e5f-6071-8293-a4b5c6d7e8f9", BoardSerial: "FROMROOT1",
		MachineID: strings.ToLower(machineID), RootFSUUID: rootFS}
	if got := Load(fsys, copyDir); got != want {
		t.Fatalf("Load = %+v\nwant %+v", got, want)
	}
	fsys.MapFS[relative(copiedSerial)] = rootFile("PF2ABC9X\n")
	want.BoardSerial = "PF2ABC9X"
	if got := Load(fsys, copyDir); got != want {
		t.Fatalf("with a copy: Load = %+v\nwant %+v", got, want)
	}
}

// A malformed, oversized or newer facts file adds nothing.
func TestLoadIgnoresAFileItCannotTrust(t *testing.T) {
	want := Read(unprivileged(nil))
	for name, data := range map[string]string{
		"missing":     "",
		"not json":    "{",
		"unknown key": `{"v":1,"board_serial":"X1234567","owner":"root"}`,
		"version 2":   `{"v":2,"board_serial":"X1234567"}`,
		"no version":  `{"board_serial":"X1234567"}`,
		"two objects": `{"v":1,"board_serial":"X1234567"}{"v":1}`,
		"not normal":  `{"v":1,"system_uuid":"6A3B1C2D-4E5F-6071-8293-A4B5C6D7E8F9"}`,
		"placeholder": `{"v":1,"board_serial":"Default string"}`,
		"oversized":   `{"v":1,"board_serial":"X1234567"}` + strings.Repeat(" ", maxFileBytes),
	} {
		fsys := unprivileged(nil)
		if data != "" {
			fsys.MapFS[relative(legacyName)] = rootFile(data)
		}
		if got := Load(fsys, copyDir); got != want {
			t.Errorf("%s: Load = %+v, want %+v", name, got, want)
		}
	}
}

// A copy or facts file counts only when root alone could have put it
// there. A /run/gpuworks the service account once owned may still hold a
// value it forged: a file owned by another account, writable by the group
// or others, a link, or reached through a directory that is a link or that
// another account owns or may write adds nothing, and Load goes on to the
// next source as if it were missing.
func TestLoadTakesOnlyWhatRootAlonePutThere(t *testing.T) {
	const forgedUUID = "6a3b1c2d-4e5f-6071-8293-a4b5c6d7e8f9"
	forged := map[string]string{copiedUUID: forgedUUID + "\n", copiedSerial: "FORGED-SERIAL\n"}
	for name, change := range map[string]func(fstest.MapFS){
		"copies owned by the service account": func(fsys fstest.MapFS) {
			for _, c := range []string{copiedUUID, copiedSerial} {
				fsys[relative(c)].Sys = ownedBy(serviceUID)
			}
		},
		"copies the group may write": func(fsys fstest.MapFS) {
			for _, c := range []string{copiedUUID, copiedSerial} {
				fsys[relative(c)].Mode = 0o460
			}
		},
		"copies others may write": func(fsys fstest.MapFS) {
			for _, c := range []string{copiedUUID, copiedSerial} {
				fsys[relative(c)].Mode = 0o446
			}
		},
		"copies that are links": func(fsys fstest.MapFS) {
			fsys["etc/forged"] = rootFile(forgedUUID + "\n")
			for _, c := range []string{copiedUUID, copiedSerial} {
				fsys[relative(c)] = &fstest.MapFile{Data: []byte("../../../etc/forged"), Mode: fs.ModeSymlink | 0o777, Sys: ownedBy(0)}
			}
		},
		"a copy directory the service account owns": func(fsys fstest.MapFS) {
			fsys[relative(copyDir)].Sys = ownedBy(serviceUID)
		},
		"a copy directory the group may write": func(fsys fstest.MapFS) {
			fsys[relative(copyDir)].Mode = fs.ModeDir | 0o775
		},
		"a copy directory that is a link": func(fsys fstest.MapFS) {
			fsys["etc/forged/product_uuid"] = rootFile(forgedUUID + "\n")
			fsys["etc/forged/board_serial"] = rootFile("FORGED-SERIAL\n")
			delete(fsys, relative(copiedUUID))
			delete(fsys, relative(copiedSerial))
			fsys[relative(copyDir)] = &fstest.MapFile{Data: []byte("../../etc/forged"), Mode: fs.ModeSymlink | 0o777, Sys: ownedBy(0)}
		},
		"a run directory the service account owns": func(fsys fstest.MapFS) {
			fsys[relative(RunDir)].Sys = ownedBy(serviceUID)
		},
		"a run directory others may write": func(fsys fstest.MapFS) {
			fsys[relative(RunDir)].Mode = fs.ModeDir | 0o777
		},
		"no run directory entry to vouch for it": func(fsys fstest.MapFS) {
			delete(fsys, relative(RunDir))
		},
	} {
		t.Run(name, func(t *testing.T) {
			fsys := unprivileged(forged)
			change(fsys.MapFS)
			if got := Load(fsys, copyDir); got != Read(unprivileged(nil)) {
				t.Fatalf("Load = %+v, want nothing from the forged copies", got)
			}
		})
	}

	// The facts file an earlier release's drop-in writes is held to the
	// same rule; one root wrote, as that writer did, still counts.
	for name, file := range map[string]*fstest.MapFile{
		"owned by the service account": {Data: []byte(legacyFacts), Mode: 0o440, Sys: ownedBy(serviceUID)},
		"the group may write":          {Data: []byte(legacyFacts), Mode: 0o460, Sys: ownedBy(0)},
		"others may write":             {Data: []byte(legacyFacts), Mode: 0o442, Sys: ownedBy(0)},
	} {
		fsys := unprivileged(nil)
		fsys.MapFS[relative(legacyName)] = file
		if got := Load(fsys, copyDir); got != Read(unprivileged(nil)) {
			t.Errorf("facts file %s: Load = %+v, want nothing from it", name, got)
		}
	}
	fsys := unprivileged(nil)
	fsys.MapFS[relative(legacyName)] = rootFile(legacyFacts)
	fsys.MapFS[relative(RunDir)].Sys = ownedBy(serviceUID)
	if got := Load(fsys, copyDir); got != Read(unprivileged(nil)) {
		t.Errorf("facts file in a run directory the service account owns: Load = %+v", got)
	}
	fsys.MapFS[relative(RunDir)].Sys = ownedBy(0)
	if got := Load(fsys, copyDir); got.BoardSerial != "FROMROOT1" {
		t.Errorf("facts file root wrote: Load = %+v", got)
	}
}

// Parse is strict, and reads the file the earlier drop-in wrote.
func TestParseIsStrict(t *testing.T) {
	f, err := Parse([]byte(legacyFacts))
	want := Facts{V: 1, SystemUUID: "6a3b1c2d-4e5f-6071-8293-a4b5c6d7e8f9", BoardSerial: "FROMROOT1",
		MachineID: "ffffffffffffffffffffffffffffffee", RootFSUUID: "dead-beef"}
	if err != nil || f != want {
		t.Fatalf("Parse = %+v, %v", f, err)
	}
	if _, err := Parse([]byte(`{"v":1,"system_uuid":1}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a number for a string = %v", err)
	}
	if empty, err := Parse([]byte(`{"v":1}`)); err != nil || empty != (Facts{V: 1}) {
		t.Fatalf("no facts = %+v, %v", empty, err)
	}
}

// Salted digests each fact as its kind, the system UUID as a node's host,
// so the server's machine and a node on it share a digest under one salt;
// unknown facts stay unknown, and two salts give unrelated digests.
func TestSaltedDigestsEachFactAsItsKind(t *testing.T) {
	f := Read(host())
	salt := []byte("pkg\x00acme_backup\x00s")
	s := f.Salted(salt)
	if s.SystemUUID != hwident.Part(salt, hwident.KindHost, f.SystemUUID) ||
		s.BoardSerial != hwident.Part(salt, hwident.KindBoardSerial, "PF2ABC9X") ||
		s.MachineID != hwident.Part(salt, hwident.KindMachineID, f.MachineID) ||
		s.RootFSUUID != hwident.Part(salt, hwident.KindRootFS, rootFS) {
		t.Fatalf("Salted = %+v", s)
	}
	if s.SystemUUID.Tail != "3432" || s.BoardSerial.Tail != "BC9X" || s.MachineID.Tail != "cdef" {
		t.Fatalf("tails = %+v", s)
	}
	if again := f.Salted(salt); again != s {
		t.Fatal("one salt gave two answers")
	}
	if other := f.Salted([]byte("t")); other.SystemUUID.H == s.SystemUUID.H || other.SystemUUID.Tail != s.SystemUUID.Tail {
		t.Fatalf("another salt = %+v", other)
	}
	if none := (Facts{V: 1}).Salted(salt); none != (Salted{}) {
		t.Fatalf("no facts salted = %+v", none)
	}
}

// macOS gives the platform UUID and serial number through ioreg.
func TestParseIOReg(t *testing.T) {
	out := `+-o J316sAP  <class IOPlatformExpertDevice, id 0x100000202, registered, matched, active, busy 0 (12 ms), retain 39>
    {
      "IOPlatformSerialNumber" = "C02XG1ABJGH5"
      "IOPlatformUUID" = "6A3B1C2D-4E5F-6071-8293-A4B5C6D7E8F9"
      "model" = <"MacBookPro18,1">
    }
`
	want := Facts{V: 1, SystemUUID: "6a3b1c2d-4e5f-6071-8293-a4b5c6d7e8f9", BoardSerial: "C02XG1ABJGH5"}
	if got := ParseIOReg(out); got != want {
		t.Fatalf("ParseIOReg = %+v", got)
	}
	if got := ParseIOReg(""); got != (Facts{V: 1}) {
		t.Fatalf("no output = %+v", got)
	}
}

// Local reads once and never panics, whatever the host.
func TestLocalIsStable(t *testing.T) {
	if a, b := Local(), Local(); a != b || a.V != FileVersion {
		t.Fatalf("Local = %+v then %+v", a, b)
	}
}
