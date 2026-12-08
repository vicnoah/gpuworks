package selfinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ServiceStoppedStep is a step a separately built server adds to install
// that changes the installation's data while no server runs, such as
// converting its main database to another format (docs/adr/0093). A build
// without such steps installs exactly as before.
//
// install runs them in the order given (Installer.WithServiceStoppedSteps):
//
//   - Check runs after preflight, before install replaces the binary or
//     writes server.yaml; a refusal leaves those untouched. It reports
//     whether Apply has work to do, and must not change anything.
//   - When any step has work, install stops the installation's service,
//     confirms its addresses are released, and snapshots the binary,
//     database, master key and server.yaml into backups/ (the same snapshot
//     upgrade takes) before it changes anything.
//   - Apply runs once the binary, server.yaml, install hooks and service
//     definition are in place and the tree belongs to the service account,
//     before the service starts. account is the user and group the service
//     runs as; work on the data is done by a command run as it
//     (Command.As), so its files are the service's. A failure leaves the
//     service stopped, and the error names the snapshot to go back to.
//
// Both methods must be idempotent: running install again repeats them.
//
// upgrade by a build that has steps runs those of the release it stages,
// not its own, through the staged binary's `service-stopped-steps`
// subcommand (ServiceStoppedStepsCommand; docs/adr/0093 amendment R2):
// `check` before anything changes, `apply` with the service stopped, after
// a snapshot and with the binary in place. Check and Apply may then assume
// only that the binary and the database helper (gpuworks-dqlite) the
// archive held lie beside each other. A build without steps upgrades as
// before.
type ServiceStoppedStep interface {
	Check(ctx context.Context, run Runner, layout Layout) (pending bool, err error)
	Apply(ctx context.Context, run Runner, layout Layout, account ServiceAccount) error
}

// WithServiceStoppedSteps sets the build's stopped-service steps (see
// ServiceStoppedStep).
func (i *Installer) WithServiceStoppedSteps(steps ...ServiceStoppedStep) *Installer {
	i.stoppedSteps = append([]ServiceStoppedStep(nil), steps...)
	return i
}

// ServiceStoppedSteps are the steps install runs, in order.
func (i *Installer) ServiceStoppedSteps() []ServiceStoppedStep {
	return append([]ServiceStoppedStep(nil), i.stoppedSteps...)
}

// checkStoppedSteps refuses a cluster member, then runs every step's Check
// and reports whether any has work.
func (i *Installer) checkStoppedSteps(ctx context.Context) (bool, error) {
	if len(i.stoppedSteps) == 0 {
		return false, nil
	}
	if err := i.refuseClusterMember("install"); err != nil {
		return false, err
	}
	pending := false
	for n, step := range i.stoppedSteps {
		work, err := step.Check(ctx, i.deps.Run, i.layout)
		if err != nil {
			return false, fmt.Errorf("install step %d with the service stopped (%T): %w; %s", n+1, step, err, i.unchanged())
		}
		pending = pending || work
	}
	return pending, nil
}

// pendingInstallName is the record, in the data directory, of a
// stopped-service install that has not completed: the snapshot it took
// before it changed anything, the sha256 of the binary that snapshot holds
// (replaced), the sha256 of the binary that install put in place
// (installed), and a fingerprint of the database files after it. It records
// no fact about the installation; docs/adr/0093 decision 2 has the table it
// follows. Nothing picks a way back from release ids.
const pendingInstallName = ".gpuworks-pending-install.json"

// pendingInstall is the record's content.
type pendingInstall struct {
	Snapshot        string `json:"snapshot"`
	ReplacedSHA256  string `json:"replaced_sha256"`
	InstalledSHA256 string `json:"installed_sha256"`
	Data            string `json:"data"`
}

// stopForStoppedSteps stops the installation's service, confirms nothing
// still serves its addresses, and settles the way back by the record (ADR
// 0093 decision 2):
//
//   - the record's snapshot exists, the installed binary is the one the
//     recorded install put in place and the database is as it left it: that
//     snapshot is the way back; no snapshot is taken, and the record now
//     names this binary as the installed one;
//   - the same, but the snapshot is gone: the way back is the cold backup;
//     no snapshot is taken (it would hold the failed build), and the record
//     names this binary as the installed one;
//   - anything else (no record, a binary restored by hand, another release
//     installed since, a database that changed): a fresh snapshot, recorded
//     with the binary it holds, this binary and the database. When the
//     installed binary already is this one, that snapshot holds no binary to
//     go back to: it is not recorded, and the way back is the cold backup.
//
// Once a snapshot is written the steps are checked again: writing it may
// have used up what a step needs (free space). A refusal then restarts the
// service and removes the snapshot. A refusal claims only that this run
// changed nothing.
func (i *Installer) stopForStoppedSteps(ctx context.Context, previous installation, hasPrevious bool) (stoppedSnapshot, error) {
	var svc *Service
	if hasPrevious {
		s := i.service(previous.Mode, previous.ServiceUser, i.unitConfig(previous.ServiceUser, previous.Mode))
		svc = &s
	}
	wasActive := false
	restart := func() {
		if svc != nil && wasActive {
			if err := svc.Start(ctx); err != nil {
				i.io.Warn("warning: could not start the previous service again: %v", err)
			}
		}
	}
	// A record that cannot be read leaves the way back to the operator: the
	// service is not stopped and no snapshot taken in its place.
	if _, unreadable := i.readPendingRecord(); unreadable != nil {
		return stoppedSnapshot{}, fmt.Errorf("%w; this run changed nothing", unreadable)
	}
	if err := i.checkSnapshotSpace("pre-install"); err != nil {
		return stoppedSnapshot{}, fmt.Errorf("%w; %s", err, i.unchanged())
	}
	if svc != nil {
		wasActive = svc.Active(ctx)
		i.io.Say("stopping the service: this install changes its data while it is stopped")
		if err := svc.Stop(ctx); err != nil {
			return stoppedSnapshot{}, fmt.Errorf("stop the service: %w", err)
		}
		if err := i.checkAddrsReleased(ctx, previous.Config, "install"); err != nil {
			restart()
			return stoppedSnapshot{}, fmt.Errorf("%w; %s", err, i.unchanged())
		}
	}
	self, err := i.selfSum()
	if err != nil {
		restart()
		return stoppedSnapshot{}, fmt.Errorf("read this binary: %w; %s", err, i.unchanged())
	}
	record, way, unreadable := i.pendingWayBack()
	if way == wayUnreadable {
		restart()
		return stoppedSnapshot{}, fmt.Errorf("%w; this run changed nothing", unreadable)
	}
	if way != wayNone {
		record.InstalledSHA256 = self
		if err := i.writeRecord(ctx, record); err != nil {
			restart()
			return stoppedSnapshot{}, fmt.Errorf("update the pending-install record: %w; %s", err, i.unchanged())
		}
		if way == wayReuse {
			i.io.Say("an earlier run of install already replaced the binary; the way back is %s", record.Snapshot)
			return stoppedSnapshot{path: record.Snapshot}, nil
		}
		i.io.Warn("warning: the snapshot an earlier run of install recorded, %s, is gone; the way back is the cold backup", record.Snapshot)
		return stoppedSnapshot{coldBackup: true, gone: record.Snapshot}, nil
	}
	unchanged := i.unchanged()
	i.io.Say("backing up the database, master key, server.yaml and current binary")
	path, err := i.createBackup(ctx, previous.ReleaseID)
	if err != nil {
		restart()
		return stoppedSnapshot{}, fmt.Errorf("create the pre-install snapshot: %w; %s", err, unchanged)
	}
	if err := i.verifySnapshot(path); err != nil {
		_ = os.Remove(path)
		restart()
		return stoppedSnapshot{}, fmt.Errorf("%w; %s", err, unchanged)
	}
	for n, step := range i.stoppedSteps {
		if _, err := step.Check(ctx, i.deps.Run, i.layout); err != nil {
			_ = os.Remove(path)
			restart()
			return stoppedSnapshot{}, fmt.Errorf("install step %d with the service stopped (%T), checked again after the snapshot: %w; %s", n+1, step, err, unchanged)
		}
	}
	held, err := fileSum(i.layout.Binary())
	if err != nil {
		_ = os.Remove(path)
		restart()
		return stoppedSnapshot{}, fmt.Errorf("read the installed binary: %w; %s", err, unchanged)
	}
	if held == self {
		// The snapshot holds this binary: no way back to record.
		i.forgetSnapshot()
		return stoppedSnapshot{path: path, coldBackup: true}, nil
	}
	if err := i.writeRecord(ctx, pendingInstall{Snapshot: path, ReplacedSHA256: held, InstalledSHA256: self}); err != nil {
		_ = os.Remove(path)
		restart()
		return stoppedSnapshot{}, fmt.Errorf("record the pre-install snapshot: %w; %s", err, unchanged)
	}
	return stoppedSnapshot{path: path}, nil
}

// pendingWay is what the record says at a stop.
type pendingWay int

const (
	wayNone       pendingWay = iota // no usable record: take a fresh snapshot
	wayReuse                        // the recorded snapshot is the way back
	wayColdBackup                   // the recorded install's snapshot is gone
	wayUnreadable                   // a record that cannot be read: refuse (UnreadableRecordError)
)

// pendingWayBack reads the record against the installed binary and the
// database (see stopForStoppedSteps). A record that is there but cannot be
// read is wayUnreadable, with its *UnreadableRecordError; it is never taken
// for no record.
func (i *Installer) pendingWayBack() (pendingInstall, pendingWay, *UnreadableRecordError) {
	record, unreadable := i.readPendingRecord()
	if unreadable != nil {
		return pendingInstall{}, wayUnreadable, unreadable
	}
	if record.Snapshot == "" || record.InstalledSHA256 == "" || record.Data == "" {
		return pendingInstall{}, wayNone, nil
	}
	if !i.recordMatchesInstall(record) {
		return pendingInstall{}, wayNone, nil
	}
	if filepath.Dir(filepath.Clean(record.Snapshot)) == filepath.Clean(i.layout.BackupsDir) {
		if info, err := os.Lstat(record.Snapshot); err == nil && info.Mode().IsRegular() {
			return record, wayReuse, nil
		}
	}
	return record, wayColdBackup, nil
}

// recordMatchesInstall says whether the record is the way back of what is
// installed now: the binary it put in place (one that cannot be read is not
// it) over the data it was taken from.
func (i *Installer) recordMatchesInstall(record pendingInstall) bool {
	installed, err := fileSum(i.layout.Binary())
	return err == nil && installed == record.InstalledSHA256 && i.dataFingerprint() == record.Data
}

// readPendingRecord reads the record: the zero record when there is none, an
// *UnreadableRecordError when it is there but cannot be read.
func (i *Installer) readPendingRecord() (pendingInstall, *UnreadableRecordError) {
	path := filepath.Join(i.layout.DataDir, pendingInstallName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return pendingInstall{}, nil
	}
	if err == nil && len(raw) == 0 {
		err = errors.New("it is empty")
	}
	var record pendingInstall
	if err == nil {
		if jsonErr := json.Unmarshal(raw, &record); jsonErr != nil {
			err = fmt.Errorf("it is not JSON: %w", jsonErr)
		}
	}
	if err != nil {
		return pendingInstall{}, &UnreadableRecordError{Path: path, Snapshots: i.snapshotCandidates(), Err: err, layout: i.layout}
	}
	return record, nil
}

// UnreadableRecordError is a pending-install record that is there but cannot
// be read: empty, not JSON, or not readable by this run. Its writer was cut
// off (a power loss before the record reached the disk), so an earlier run of
// install or upgrade may already have replaced the binary and changed the
// database, and which snapshot is its way back is not known. install refuses
// rather than take a fresh snapshot in its place; Snapshots are the
// candidates in backups/, newest first. Err is why the record cannot be read.
type UnreadableRecordError struct {
	Path      string
	Snapshots []string
	Err       error
	layout    Layout
}

func (e *UnreadableRecordError) Error() string {
	back := "backups/ holds no snapshot: the way back is the cold backup taken before that run"
	if len(e.Snapshots) > 0 {
		back = fmt.Sprintf("its snapshot is one of %s, most likely the first, which is the newest; to go back, stop the service, restore that snapshot (its bin/ files beside %s, data/* to %s, server.yaml to %s), follow recovery.txt in any operation directory the step left, then start the service",
			strings.Join(e.Snapshots, ", "), filepath.Dir(e.layout.Binary()), e.layout.DataDir, e.layout.ConfigPath())
	}
	return fmt.Sprintf("%s, the record of an install or upgrade that has not completed, cannot be read (%v): an earlier run may already have replaced the binary and changed the database. %s; or, to go on from the installation as it is, remove %s and run install again",
		e.Path, e.Err, back, e.Path)
}

func (e *UnreadableRecordError) Unwrap() error { return e.Err }

// snapshotCandidates are the snapshots in backups/, newest first by the stamp
// their names carry; names without a stamp come last.
func (i *Installer) snapshotCandidates() []string {
	entries, err := os.ReadDir(i.layout.BackupsDir)
	if err != nil {
		return nil
	}
	var found []backupSnapshot
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), backupSuffix) {
			continue
		}
		at, _ := backupStampAt(entry.Name())
		found = append(found, backupSnapshot{name: entry.Name(), at: at})
	}
	slices.SortFunc(found, func(a, b backupSnapshot) int {
		if c := b.at.Compare(a.at); c != 0 {
			return c
		}
		return strings.Compare(b.name, a.name)
	})
	paths := make([]string, 0, len(found))
	for _, c := range found {
		paths = append(paths, filepath.Join(i.layout.BackupsDir, c.name))
	}
	return paths
}

// writeRecord writes the record with the database as it is now.
func (i *Installer) writeRecord(ctx context.Context, record pendingInstall) error {
	record.Data = i.dataFingerprint()
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return i.writeInstalled(ctx, filepath.Join(i.layout.DataDir, pendingInstallName), raw, 0o600)
}

// refreshRecordData records the database as a failed run left it, so that a
// rerun recognises it; a database that changes after that (a server ran on
// it) no longer matches, and the recorded snapshot is out of date.
func (i *Installer) refreshRecordData(ctx context.Context) {
	raw, err := os.ReadFile(filepath.Join(i.layout.DataDir, pendingInstallName))
	if err != nil {
		return
	}
	var record pendingInstall
	if json.Unmarshal(raw, &record) != nil {
		return
	}
	if err := i.writeRecord(ctx, record); err != nil {
		i.io.Warn("warning: could not update the pending-install record: %v", err)
	}
}

// dataFingerprint is the content of the main database: the sha256 of
// gpuworks.db and of its -wal (a missing -wal counts as an empty one), and
// whether the replicated database exists. -shm is left out: it is SQLite's
// shared-memory index, which a read-only open rewrites, not data; and
// metadata such as mtime is left out because a read-only open touches it.
// install reads the whole database for its snapshot anyway, so hashing it
// costs about the same again.
func (i *Installer) dataFingerprint() string {
	var b strings.Builder
	for _, name := range []string{"gpuworks.db", "gpuworks.db-wal"} {
		sum, err := fileSum(filepath.Join(i.layout.DataDir, name))
		switch {
		case err == nil:
		case errors.Is(err, os.ErrNotExist) && name == "gpuworks.db-wal":
			sum = emptySHA256
		case errors.Is(err, os.ErrNotExist):
			sum = "-"
		default:
			sum = "unreadable"
		}
		fmt.Fprintf(&b, "%s:%s;", name, sum)
	}
	if info, err := os.Lstat(filepath.Join(i.layout.DataDir, "gpuworks.db.dqlite")); err == nil && info.IsDir() {
		b.WriteString("gpuworks.db.dqlite:dir;")
	} else {
		b.WriteString("gpuworks.db.dqlite:-;")
	}
	return b.String()
}

// emptySHA256 is the sha256 of no bytes.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// selfSum is the sha256 of the binary running this install.
func (i *Installer) selfSum() (string, error) {
	self, err := i.selfPath()
	if err != nil {
		return "", err
	}
	return fileSum(self)
}

// unchanged says what a refusal before any change can claim: this run
// changed nothing, and, when the record shows an earlier run replaced the
// binary, where the way back is.
func (i *Installer) unchanged() string {
	switch record, way, unreadable := i.pendingWayBack(); way {
	case wayUnreadable:
		return "this run changed nothing, but " + unreadable.Error()
	case wayReuse:
		return "this run changed nothing, but an earlier run of install already replaced the binary; the way back is the snapshot " + record.Snapshot
	case wayColdBackup:
		return "this run changed nothing, but an earlier run of install already replaced the binary, and its snapshot " + record.Snapshot + " is gone; the way back is the cold backup"
	}
	return "this run changed nothing"
}

// forgetSnapshot removes the pending-install record: no install is pending.
func (i *Installer) forgetSnapshot() {
	_ = os.Remove(filepath.Join(i.layout.DataDir, pendingInstallName))
}

// stoppedSnapshot is the way back a failed stopped-service install names.
type stoppedSnapshot struct {
	path string
	// coldBackup: the way back is the cold backup taken before the first run
	// of this install. path, when set, is a snapshot that holds this release's
	// binary; gone, when set, is the recorded snapshot that no longer exists.
	coldBackup bool
	gone       string
}

// leftStopped explains a failure after the service was stopped: it stays
// stopped, and how to go back.
func (i *Installer) leftStopped(err error, snap stoppedSnapshot) error {
	back := fmt.Sprintf("restore the snapshot %s (bin/gpuworks to %s, bin/%s, when it holds one, to %s, data/* to %s, server.yaml to %s) and follow recovery.txt in any operation directory the step names, then start the service",
		snap.path, i.layout.Binary(), helperName, i.layout.helperPath(), i.layout.DataDir, i.layout.ConfigPath())
	switch {
	case snap.coldBackup && snap.gone != "":
		back = fmt.Sprintf("restore the cold backup taken before the first run of this install: the snapshot an earlier run recorded, %s, is gone", snap.gone)
	case snap.coldBackup:
		back = fmt.Sprintf("restore the cold backup taken before the first run of this install: no earlier run recorded its snapshot, and %s holds this release's binary", snap.path)
	}
	return fmt.Errorf("%w; the service was left stopped. To go back, %s; or fix the cause and run install again", err, back)
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// checkSnapshotSpace refuses when the snapshot (the members upgrade's
// snapshot takes, the replicated database's directory included) would not
// fit where it is written. Sizes are uncompressed, so the estimate is
// conservative.
func (i *Installer) checkSnapshotSpace(label string) error {
	var need uint64
	for _, member := range i.backupMembers() {
		if info, err := os.Stat(member); err == nil && info.Mode().IsRegular() {
			need += uint64(info.Size())
		}
	}
	replica, err := replicaSize(i.layout)
	if err != nil {
		return err
	}
	need += uint64(replica)
	probe := i.layout.BackupsDir
	for !fileExists(probe) {
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	if i.deps.FreeBytes == nil {
		return nil
	}
	free, err := i.deps.FreeBytes(probe)
	if err != nil {
		return nil //nolint:nilerr // Free-space measurement is advisory on unsupported filesystems, as in preflight.
	}
	if free < need {
		return fmt.Errorf("the %s snapshot needs %d bytes in %s, %d are free", label, need, probe, free)
	}
	return nil
}

// applyStoppedSteps runs every step's Apply as the service account.
func (i *Installer) applyStoppedSteps(ctx context.Context, cfg UnitConfig) error {
	account, err := i.serviceAccount(cfg)
	if err != nil {
		return err
	}
	// As in upgrade (applyStagedSteps): this process ignores SIGINT, SIGTERM
	// and SIGHUP until the steps return, the steps run on a context those
	// signals do not cancel, and every command they run as the account is
	// in a process group of its own (Command.As), which is the group an
	// operator sends SIGTERM to in order to stop it.
	resume := i.holdSignals()
	defer resume()
	ctx = context.WithoutCancel(ctx)
	for n, step := range i.stoppedSteps {
		if err := step.Apply(ctx, i.deps.Run, i.layout, account); err != nil {
			return fmt.Errorf("install step %d with the service stopped (%T): %w", n+1, step, err)
		}
	}
	return nil
}

// serviceAccount is the user and group the service of cfg runs as: the
// unit's User= and Group=, root for a root service, and whoever runs install
// for a detached one.
func (i *Installer) serviceAccount(cfg UnitConfig) (ServiceAccount, error) {
	name := cfg.ServiceUser
	switch name {
	case "":
		egid := os.Getegid
		if i.deps.Egid != nil {
			egid = i.deps.Egid
		}
		return ServiceAccount{Name: currentUserName(), UID: uint32(i.deps.Euid()), GID: uint32(egid())}, nil
	case "root":
		return ServiceAccount{Name: "root"}, nil
	}
	lookup := i.deps.LookupAccount
	if lookup == nil {
		lookup = lookupAccount
	}
	account, err := lookup(name)
	if err != nil {
		return ServiceAccount{}, fmt.Errorf("resolve service account %s: %w", name, err)
	}
	uid, err := strconv.ParseUint(account.UID, 10, 32)
	if err != nil {
		return ServiceAccount{}, fmt.Errorf("account %s has uid %q: %w", name, account.UID, err)
	}
	gidText := account.GID
	if cfg.ServiceGroup != "" {
		group, err := i.lookupCredentialGroup()
		if err != nil {
			return ServiceAccount{}, fmt.Errorf("resolve service group %s: %w", cfg.ServiceGroup, err)
		}
		gidText = group.Gid
	}
	gid, err := strconv.ParseUint(gidText, 10, 32)
	if err != nil {
		return ServiceAccount{}, fmt.Errorf("account %s has gid %q: %w", name, gidText, err)
	}
	return ServiceAccount{Name: name, UID: uint32(uid), GID: uint32(gid)}, nil
}
