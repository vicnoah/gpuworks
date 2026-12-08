package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gpuworks.ai/gpuworks/internal/server/expose"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// resetPasswordDB is an existing SQLite database: --db when given,
// otherwise gpuworks.db in the data dir resolved the way expose resolves it,
// so `/opt/gpuworks/server/gpuworks support-bundle` run from any directory
// finds the installation's database. The file must already exist: SQLite
// would otherwise create an empty one, or fail on a missing directory with a
// misleading "out of memory (14)", and neither is what the operator meant.
func resetPasswordDB(dataDir, dbPath string) (string, error) {
	return resolveExistingDatabase(dataDir, dbPath, func(path string) error {
		_, err := os.Stat(path)
		return err
	})
}

// resetPasswordDatabase is the database reset-password changes and
// support-bundle reads, resolved as resetPasswordDB resolves it. On the
// replicated backend the database is the native directory beside the path,
// and a SQLite file there is left for the open to refuse, saying how to
// convert it (docs/adr/0107).
func resetPasswordDatabase(dataDir, dbPath string, replicated bool) (string, error) {
	if !replicated {
		return resetPasswordDB(dataDir, dbPath)
	}
	return resolveExistingDatabase(dataDir, dbPath, func(path string) error {
		if _, err := os.Lstat(path); err == nil {
			return nil
		}
		_, err := os.Lstat(path + ".dqlite")
		return err
	})
}

func resolveExistingDatabase(dataDir, dbPath string, exists func(string) error) (string, error) {
	source := "--db"
	if dbPath == "" {
		var dir string
		dir, source = expose.ResolveDataDir(dataDir)
		dbPath = filepath.Join(dir, "gpuworks.db")
	}
	path, err := store.DatabaseFilePath(dbPath)
	if err != nil {
		return "", fmt.Errorf("identify password database: %w", err)
	}
	if path == "" {
		return "", fmt.Errorf("reset-password requires an existing persistent database; pass --data with the server's data directory or --db with its gpuworks.db")
	}
	if path == dbPath {
		if abs, err := filepath.Abs(path); err == nil {
			dbPath, path = abs, abs
		}
	}
	if err := exists(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("database %s (from %s) does not exist; pass --data with the server's data directory or --db with its gpuworks.db", path, source)
		}
		return "", err
	}
	return dbPath, nil
}
