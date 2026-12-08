package selfinstall

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gpuworks.ai/gpuworks/internal/filelock"
)

// A single member of a build with the cluster runtime keeps its database in a
// directory the database process writes (docs/adr/0108). It is copied only as
// a whole and only while nothing holds it.
const (
	replicaDirName = "gpuworks.db.dqlite"
	// runtimeLockName is the lease every server and maintenance command holds
	// while the database is open (store.LockRuntimeDatabase).
	runtimeLockName = "gpuworks.db.runtime.lock"
	// helperLockName is held by the database process while it runs.
	helperLockName = replicaDirName + ".helper.lock"
	// replicaRestoreName and replicaReplacedName are where a restore stages
	// the snapshot's replica and parks the one it replaces.
	replicaRestoreName  = ".gpuworks.db.dqlite.restore"
	replicaReplacedName = ".gpuworks.db.dqlite.replaced"

	backupReplicaPrefix = backupDataPrefix + replicaDirName + "/"

	// replicaLockWait bounds the wait for the database process to see its
	// server gone (Pdeathsig); a slow close was already waited for by the
	// service manager or the server itself.
	replicaLockWait  = 10 * time.Second
	replicaLockPause = 200 * time.Millisecond
)

// ErrReplicaInUse is a replicated database something still holds: a server, a
// maintenance command or the database process.
var ErrReplicaInUse = errors.New("the replicated database is in use")

func (l Layout) replicaDir() string { return filepath.Join(l.DataDir, replicaDirName) }

// hasReplica reports whether the data directory holds a replicated database.
func (l Layout) hasReplica() (bool, error) {
	info, err := os.Lstat(l.replicaDir())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%s is not a directory", l.replicaDir())
	}
	return true, nil
}

// replicaEntries lists the replica directory as archive entries: the
// directory itself, then everything in it by name. A link or a special file
// refuses the snapshot: a copy of it is not the database.
func replicaEntries(layout Layout) ([]backupEntry, int64, error) {
	root := layout.replicaDir()
	var entries []backupEntry
	var size int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := backupReplicaPrefix
		if rel != "." {
			name += filepath.ToSlash(rel)
		}
		switch {
		case info.IsDir():
			if rel != "." {
				name += "/"
			}
			entries = append(entries, backupEntry{path: path, name: name, dir: true})
		case info.Mode().IsRegular():
			entries = append(entries, backupEntry{path: path, name: name})
			size += info.Size()
		default:
			return fmt.Errorf("the replicated database holds %s, which is not a regular file or directory; a snapshot of it would not be the database", path)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	// WalkDir visits in lexical order already; sorting states the contract.
	sort.SliceStable(entries, func(a, b int) bool { return entries[a].name < entries[b].name })
	return entries, size, nil
}

// replicaSize is the bytes a copy of the replica takes, uncompressed.
func replicaSize(layout Layout) (int64, error) {
	present, err := layout.hasReplica()
	if err != nil || !present {
		return 0, err
	}
	_, size, err := replicaEntries(layout)
	return size, err
}

// holdReplica takes the server's runtime lease and the database process's
// lock without creating either file, waiting at most replicaLockWait. A lock
// file that is missing while the replica exists is refused: every path that
// creates a replica creates its lock first, so its absence is not proof that
// nothing uses it. With no replica a missing lock file is skipped.
func (i *Installer) holdReplica() (func(), error) {
	present, err := i.layout.hasReplica()
	if err != nil {
		return nil, err
	}
	var releases []func() error
	release := func() {
		for k := len(releases) - 1; k >= 0; k-- {
			_ = releases[k]()
		}
	}
	for _, name := range []string{runtimeLockName, helperLockName} {
		path := filepath.Join(i.layout.DataDir, name)
		unlock, err := i.acquireReplicaLock(path)
		if errors.Is(err, os.ErrNotExist) && !present {
			continue
		}
		if errors.Is(err, os.ErrNotExist) {
			release()
			return nil, fmt.Errorf("%w: %s holds a replicated database but %s is missing, so nothing proves it is stopped", ErrReplicaInUse, i.layout.replicaDir(), path)
		}
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, unlock)
	}
	return release, nil
}

func (i *Installer) acquireReplicaLock(path string) (func() error, error) {
	attempts := int(replicaLockWait / replicaLockPause)
	for attempt := 0; ; attempt++ {
		unlock, err := filelock.AcquireExisting(path)
		if err == nil || !errors.Is(err, filelock.ErrBusy) {
			return unlock, err
		}
		if attempt >= attempts {
			return nil, fmt.Errorf("%w: %s is still held after %s", ErrReplicaInUse, path, replicaLockWait)
		}
		i.deps.sleep(context.Background(), replicaLockPause)
	}
}

// replicaArchiveTarget maps an archive member under the replica prefix to its
// path relative to the replica directory, refusing one that would escape it.
func replicaArchiveTarget(name string) (rel string, dir bool, err error) {
	rest := strings.TrimPrefix(name, backupReplicaPrefix)
	dir = strings.HasSuffix(rest, "/") || rest == ""
	rest = strings.TrimSuffix(rest, "/")
	if rest == "" {
		return ".", true, nil
	}
	clean := filepath.Clean(filepath.FromSlash(rest))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.ToSlash(clean) != rest {
		return "", false, fmt.Errorf("backup member %q escapes the replicated database", name)
	}
	return clean, dir, nil
}
