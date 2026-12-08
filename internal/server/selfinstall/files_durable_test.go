package selfinstall

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// syncEvent is one call of syncFile: what was synced, whether it was a
// directory, and what the target held at that moment.
type syncEvent struct {
	name   string
	dir    bool
	target string
}

// recordSyncs wraps the production syncFile: every call is recorded with
// what target holds at that moment, then fails with fail(event) when that
// returns an error, or syncs for real.
func recordSyncs(t *testing.T, target string, fail func(syncEvent) error) *[]syncEvent {
	t.Helper()
	var events []syncEvent
	real := syncFile
	syncFile = func(f *os.File) error {
		info, err := f.Stat()
		if err != nil {
			t.Fatalf("sync of a closed or unreadable file %s: %v", f.Name(), err)
		}
		event := syncEvent{name: f.Name(), dir: info.IsDir(), target: readFileIfExists(target)}
		events = append(events, event)
		if fail != nil {
			if err := fail(event); err != nil {
				return err
			}
		}
		return real(f)
	}
	t.Cleanup(func() { syncFile = real })
	return &events
}

func tempsBeside(t *testing.T, path string) []string {
	t.Helper()
	matches, err := filepath.Glob(path + ".tmp*")
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

type atomicWriter struct {
	name  string
	write func(t *testing.T, dst string, content []byte) error
}

var atomicWriters = []atomicWriter{
	{"writeFileAtomic", func(_ *testing.T, dst string, content []byte) error {
		return writeFileAtomic(dst, content, 0o600)
	}},
	{"copyFileAtomic", func(t *testing.T, dst string, content []byte) error {
		src := filepath.Join(t.TempDir(), "src")
		if err := os.WriteFile(src, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return copyFileAtomic(src, dst, 0o755)
	}},
}

// The content reaches the disk before the new name does, and the new name
// before the write returns: the temporary file is synced while still open and
// before the rename (the target still holds the old content), then the
// target's directory once the target holds the new content. A filesystem that
// persists the rename before the data otherwise leaves an empty file under the
// target's name after a power loss (GWKS-730).
func TestAtomicWritesSyncTheFileBeforeTheRenameAndTheDirectoryAfter(t *testing.T) {
	for _, w := range atomicWriters {
		t.Run(w.name, func(t *testing.T) {
			dir := t.TempDir()
			dst := filepath.Join(dir, "record.json")
			writeFile(t, dst, "old", 0o600)
			events := recordSyncs(t, dst, nil)

			if err := w.write(t, dst, []byte("new")); err != nil {
				t.Fatal(err)
			}
			got := *events
			if len(got) != 2 {
				t.Fatalf("syncs = %+v, want the temporary file, then the directory", got)
			}
			if got[0].dir || filepath.Dir(got[0].name) != dir || !strings.HasPrefix(filepath.Base(got[0].name), "record.json.tmp") || got[0].target != "old" {
				t.Fatalf("first sync = %+v, want the open temporary file beside the target, before the rename", got[0])
			}
			if !got[1].dir || got[1].name != dir || got[1].target != "new" {
				t.Fatalf("second sync = %+v, want %s after the rename", got[1], dir)
			}
			if readFile(t, dst) != "new" || len(tempsBeside(t, dst)) != 0 {
				t.Fatalf("target = %q, temporaries = %v", readFile(t, dst), tempsBeside(t, dst))
			}
		})
	}
}

// A failed sync of the content is the write's error: the target keeps its old
// content and the temporary file is removed. A failed sync of the directory
// is the write's error too: the rename happened but is not known to be
// durable. A failed rename never syncs the directory, and leaves no
// temporary file.
func TestAtomicWritesReportSyncAndRenameFailures(t *testing.T) {
	syncErr := errors.New("injected sync failure")
	for _, w := range atomicWriters {
		t.Run(w.name+"/file sync", func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "record.json")
			writeFile(t, dst, "old", 0o600)
			recordSyncs(t, dst, func(e syncEvent) error {
				if !e.dir {
					return syncErr
				}
				return nil
			})
			if err := w.write(t, dst, []byte("new")); !errors.Is(err, syncErr) {
				t.Fatalf("err = %v, want the sync failure", err)
			}
			if readFile(t, dst) != "old" || len(tempsBeside(t, dst)) != 0 {
				t.Fatalf("target = %q, temporaries = %v", readFile(t, dst), tempsBeside(t, dst))
			}
		})
		t.Run(w.name+"/directory sync", func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "record.json")
			writeFile(t, dst, "old", 0o600)
			recordSyncs(t, dst, func(e syncEvent) error {
				if e.dir {
					return syncErr
				}
				return nil
			})
			if err := w.write(t, dst, []byte("new")); !errors.Is(err, syncErr) {
				t.Fatalf("err = %v, want the directory sync failure", err)
			}
			if len(tempsBeside(t, dst)) != 0 {
				t.Fatalf("temporaries = %v", tempsBeside(t, dst))
			}
		})
		t.Run(w.name+"/rename", func(t *testing.T) {
			// A non-empty directory where the file goes: the rename fails.
			dst := filepath.Join(t.TempDir(), "record.json")
			writeFile(t, filepath.Join(dst, "keep"), "x", 0o600)
			events := recordSyncs(t, dst, nil)
			if err := w.write(t, dst, []byte("new")); err == nil {
				t.Fatal("the rename over a non-empty directory succeeded")
			}
			if got := *events; len(got) != 1 || got[0].dir {
				t.Fatalf("syncs = %+v, want only the temporary file's", got)
			}
			if len(tempsBeside(t, dst)) != 0 || readFile(t, filepath.Join(dst, "keep")) != "x" {
				t.Fatalf("temporaries = %v", tempsBeside(t, dst))
			}
		})
	}
}

// The sudo fallback does what publishTemp does, in its script: the staged
// content is synced before the mv publishes it, and the target's directory
// after. The script runs for real; sync is a stand-in on PATH that logs its
// arguments with what the target holds.
func TestPrivilegedWriteSyncsTheContentBeforeTheMoveAndTheDirectoryAfter(t *testing.T) {
	installer, runner, target := privilegedWriteFixture(t, false)
	preparePrivilegedTarget(t, runner, target, []byte("old"))
	runner.failBin = t.TempDir()
	log := filepath.Join(runner.failBin, "sync.log")
	writeFile(t, filepath.Join(runner.failBin, "sync"),
		"#!/bin/sh\nprintf '%s|%s|%s\\n' \"$*\" \"$PWD\" \"$(cat '"+target+"' 2>/dev/null)\" >> '"+log+"'\n", 0o755)

	if err := installer.writeInstalled(t.Context(), target, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(readFile(t, log)), "\n")
	if len(lines) != 2 {
		t.Fatalf("sync calls = %q, want the content, then the directory", lines)
	}
	content := strings.Split(lines[0], "|")
	if content[0] != "content" || !strings.HasPrefix(filepath.Base(content[1]), privilegedStagePrefix) || content[2] != "old" {
		t.Fatalf("first sync = %q, want the staged content, before the move", lines[0])
	}
	parent, err := filepath.EvalSymlinks(runner.parent)
	if err != nil {
		t.Fatal(err)
	}
	if dir := strings.Split(lines[1], "|"); dir[0] != parent || dir[2] != "new" {
		t.Fatalf("second sync = %q, want %s after the move", lines[1], parent)
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, []byte("new")) {
		t.Fatalf("target = %q, %v", got, err)
	}
	assertNoPrivateStages(t, runner.parent)
}

// The script's text, for the hosts the test above cannot see: the sync of the
// content is the last thing before the move, and the directory's the first
// after it; only the closing line the caller requires follows.
func TestPrivilegedWriteScriptSyncsAroundTheMove(t *testing.T) {
	const tail = "chmod \"$3\" content\nsync content\nmv \"$5\" -- content \"$2\"\nsync \"$(dirname \"$2\")\"\necho " + privilegedScriptDone + "\n"
	if !strings.HasSuffix(privilegedWriteScript, tail) {
		t.Fatalf("privilegedWriteScript ends:\n%s\nwant it to end:\n%s", privilegedWriteScript[strings.LastIndex(privilegedWriteScript, "chmod \"$3\""):], tail)
	}
}

// The snapshot's name reaches the disk before createBackup returns, so the
// record written next never names a snapshot a power loss took back.
func TestSnapshotSyncsBackupsAfterItsRename(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.writeExistingInstall("v1.0.0")
	events := recordSyncs(t, h.layout.BackupPath("v1.0.0", h.now), nil)

	path, err := h.installer.createBackup(context.Background(), "v1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	got := *events
	if len(got) == 0 || !got[len(got)-1].dir || got[len(got)-1].name != h.layout.BackupsDir || got[len(got)-1].target == "" {
		t.Fatalf("syncs = %+v, want %s synced once %s is in place", got, h.layout.BackupsDir, path)
	}
}
