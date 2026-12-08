package store

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"gpuworks.ai/gpuworks/internal/securefile"
)

// ErrSnapshotNeedsSQLite is SnapshotTo on the replicated database. A copy of
// a running replica is not a database; its snapshot is copied while it is
// stopped instead (docs/adr/0108).
var ErrSnapshotNeedsSQLite = errors.New("a live snapshot is taken of a SQLite database only; the replicated database is copied while it is stopped")

// SnapshotTo writes a consistent copy of the live database to dest, which must
// not exist yet. It is how a server that keeps running takes a SQLite
// database into a pre-upgrade backup (ADR 0040); the copy needs no
// write-ahead log.
func (s *Store) SnapshotTo(dest string) error {
	if s.backend.Replicated() {
		return ErrSnapshotNeedsSQLite
	}
	if strings.TrimSpace(dest) == "" {
		return errors.New("snapshot needs a destination")
	}
	f, err := securefile.Create(dest)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("snapshot destination %s already exists", dest)
	}
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(dest)
		return err
	}
	if err := s.db.Exec("VACUUM INTO ?", dest).Error; err != nil {
		_ = os.Remove(dest)
		return err
	}
	return securefile.Protect(dest)
}
