package selfinstall

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Points of the console copy a crash can follow: in the middle of the copy,
// and after the rewritten archive is in place but before the marker says so.
const (
	stepReplicaCopying = "replica-copying"
	stepReplicaCopied  = "replica-copied"
)

// completeReplicaSnapshot copies the stopped replicated database into the
// console upgrade's snapshot at the new release's first start, before the
// database is opened (docs/adr/0108 decision 5). The previous server and its
// database process have exited, so the copy also holds what was written
// between staging and the restart.
//
// The archive is rewritten whole: the replica first, then the snapshot's
// other members in their order, binary last. Only members outside the
// replica are taken from the old archive, so a copy repeated after a crash
// between the rewrite and clearing the marker's flag holds one replica, not
// two.
func (i *Installer) completeReplicaSnapshot(archive string) error {
	present, err := i.layout.hasReplica()
	if err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("%s holds no replicated database to snapshot", i.layout.DataDir)
	}
	release, err := i.holdReplica()
	if err != nil {
		return err
	}
	defer release()
	replica, replicaBytes, err := replicaEntries(i.layout)
	if err != nil {
		return err
	}
	others, err := i.backupMemberSizes(archive)
	if err != nil {
		return err
	}
	// Until the upgrade is confirmed the old archive, the members unpacked
	// from it and the rewritten one all exist at once.
	old, err := os.Stat(archive)
	if err != nil {
		return err
	}
	need := uint64(replicaBytes) + uint64(old.Size()) + uint64(others)
	free := i.deps.FreeBytes
	if free == nil {
		free = freeBytes
	}
	if have, err := free(i.layout.BackupsDir); err == nil && have < need {
		return fmt.Errorf("the snapshot of the replicated database needs %d bytes in %s, %d are free", need, i.layout.BackupsDir, have)
	}
	scratch, err := os.MkdirTemp(i.layout.BackupsDir, ".replica-snapshot-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	members, err := i.unpackBackupMembers(archive, scratch)
	if err != nil {
		return err
	}
	if err := crashPoint(stepReplicaCopying); err != nil {
		return err
	}
	if err := i.writeBackupEntries(archive, i.deps.now(), append(replica, members...)); err != nil {
		return err
	}
	// The rewritten archive must be in place for good before the marker says
	// the snapshot holds the database.
	if err := syncDir(i.layout.BackupsDir); err != nil {
		return err
	}
	return crashPoint(stepReplicaCopied)
}

// backupMemberSizes sums the regular members of archive outside the replica.
func (i *Installer) backupMemberSizes(archive string) (int64, error) {
	policy, err := i.sensitiveFilePolicy()
	if err != nil {
		return 0, err
	}
	reader, closeArchive, err := openBackup(archive, policy)
	if err != nil {
		return 0, err
	}
	defer closeArchive()
	var total int64
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return total, nil
		}
		if err != nil {
			return 0, err
		}
		if header.Typeflag == tar.TypeReg && !strings.HasPrefix(header.Name, backupReplicaPrefix) {
			total += header.Size
		}
	}
}

// unpackBackupMembers writes the regular members of archive outside the
// replica into scratch, in their order and with their modes, as entries a
// new archive can be written from.
func (i *Installer) unpackBackupMembers(archive, scratch string) ([]backupEntry, error) {
	policy, err := i.sensitiveFilePolicy()
	if err != nil {
		return nil, err
	}
	reader, closeArchive, err := openBackup(archive, policy)
	if err != nil {
		return nil, err
	}
	defer closeArchive()
	var entries []backupEntry
	for n := 0; ; n++ {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag != tar.TypeReg || strings.HasPrefix(header.Name, backupReplicaPrefix) {
			continue
		}
		if _, err := restoreTarget(i.layout, header.Name); err != nil {
			return nil, err
		}
		path := filepath.Join(scratch, strconv.Itoa(n))
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		if _, err := io.Copy(f, io.LimitReader(reader, maxExtractedBinaryBytes)); err != nil {
			f.Close()
			return nil, err
		}
		if mode := header.FileInfo().Mode().Perm(); mode != 0 {
			if err := f.Chmod(mode); err != nil {
				f.Close()
				return nil, err
			}
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		entries = append(entries, backupEntry{path: path, name: filepath.Clean(header.Name)})
	}
}
