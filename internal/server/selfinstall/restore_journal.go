package selfinstall

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// restoreJournalKind is the one kind of restore this package journals: an
// upgrade snapshot that holds a replicated database (docs/adr/0108 decision 6).
const restoreJournalKind = "upgrade-snapshot"

// restoreJournal is the content of RestorePendingFile while a restore of a
// replicated database is under way. The store refuses to open any database
// while the file exists, so nothing starts on half-restored data; the next
// start of a server from this release finishes the restore from Archive. It
// is written and read whole.
type restoreJournal struct {
	Kind    string `json:"kind"`
	Archive string `json:"archive"`
}

// ForeignRestoreError is a restore marker this package did not write: another
// restore (a cluster restore, or a marker from before journals) is half done.
// It is never rewritten or removed here.
type ForeignRestoreError struct{ Path string }

func (e *ForeignRestoreError) Error() string {
	return fmt.Sprintf("%s records a restore this command did not start; inspect it before restoring or starting anything", e.Path)
}

func restoreJournalPath(dataDir string) string { return filepath.Join(dataDir, RestorePendingFile) }

// readRestoreJournal returns the journal in dataDir, nil when there is none,
// or a *ForeignRestoreError for a marker that is not one of ours: empty, not
// JSON, or of another kind.
func readRestoreJournal(dataDir string) (*restoreJournal, error) {
	path := restoreJournalPath(dataDir)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 64<<10 {
		return nil, &ForeignRestoreError{Path: path}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var journal restoreJournal
	if err := json.Unmarshal(raw, &journal); err != nil || journal.Kind != restoreJournalKind || journal.Archive == "" {
		return nil, &ForeignRestoreError{Path: path}
	}
	return &journal, nil
}

// createRestoreJournal writes the journal for archive. The journal appears
// complete or not at all: it is written and synced under a temporary name,
// then linked to its own, so a crash never leaves an empty marker that would
// read as someone else's. Linking never replaces a marker: one that appeared
// since it was looked for refuses the restore.
func createRestoreJournal(dataDir, archive string) error {
	raw, err := json.Marshal(restoreJournal{Kind: restoreJournalKind, Archive: archive})
	if err != nil {
		return err
	}
	path := restoreJournalPath(dataDir)
	tmp := path + ".new"
	// A temporary journal left by a crash was never the journal.
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err := ownLikeParent(f, true); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := crashPoint(stepJournalWritten); err != nil {
		return err
	}
	if err := os.Link(tmp, path); errors.Is(err, os.ErrExist) {
		return &ForeignRestoreError{Path: path}
	} else if err != nil {
		return err
	}
	return syncDir(dataDir)
}

// syncDir makes the renames and removals in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return syncFile(d)
}
