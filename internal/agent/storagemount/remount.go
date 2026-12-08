package storagemount

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/storagerules"
)

// timedLock is a mutex that can be waited for with a limit: Remount gives up
// on the storage check and a forced remount instead of queueing behind them
// without end (ADR 0116 decision 5).
type timedLock chan struct{}

func newTimedLock() timedLock { return make(timedLock, 1) }

func (l timedLock) Lock()   { l <- struct{}{} }
func (l timedLock) Unlock() { <-l }

// lockWithin takes the lock, or reports false once d has passed or ctx is
// done.
func (l timedLock) lockWithin(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case l <- struct{}{}:
		return true
	case <-t.C:
		return false
	case <-ctx.Done():
		return false
	}
}

// RemountWait is how long a user of a storage waits for a remount that is
// under way: the four mount commands the remount runs once it holds the
// storage (the trial mount and its unmount, the unmount of the old mount and
// the new mount), each bounded by mountTimeout.
func RemountWait(mountTimeout time.Duration) time.Duration { return 4 * mountTimeout }

// Hold closes a mount point to new users and checks that nothing uses it any
// more. It returns the function that opens it again, or a refusal (a
// *proto.RPCError coded ErrorStorageRemountInUse) with the mount point left
// open.
type Hold func(path string) (release func(), err error)

// Remount takes the storage's mount off and mounts it again with its options
// now (ADR 0116 decision 5). It holds the storage check (recMu) and forced
// remounts (forceMu), so no check mounts the export in the gap; then closes
// the mount point to its users and checks they are gone (hold); then mounts
// the new options on a scratch directory, and only if that works, unmounts
// the old mount and mounts the new one. Every refusal before the unmount
// leaves the old mount as it was. A refusal is a *proto.RPCError with one of
// the ErrorStorageRemount* codes.
func (m *Manager) Remount(ctx context.Context, sp Spec, hold Hold) (Status, error) {
	if sp.Type != TypeNFS && sp.Type != TypeNFSCache || sp.Existing {
		return Status{}, fmt.Errorf("storage %s is not an NFS mount this agent makes", sp.Name)
	}
	opts, err := storagerules.EffectiveMountOptions(sp.MountOptions)
	if err != nil {
		return Status{}, err
	}
	if !m.recMu.lockWithin(ctx, m.o.MountTimeout) {
		return Status{}, remountBusy("the storage check")
	}
	defer m.recMu.Unlock()
	if !m.forceMu.lockWithin(ctx, m.o.MountTimeout) {
		return Status{}, remountBusy("the forced remount of a mount that stopped answering")
	}
	defer m.forceMu.Unlock()

	path := filepath.Clean(sp.Path)
	release, err := hold(path)
	if err != nil {
		return Status{}, err
	}
	defer release()
	log := m.o.Logger.With("storage", sp.Name, "path", path)

	if probe := m.Probe(ctx, sp); !probe.OK {
		return Status{}, &proto.RPCError{Code: proto.ErrorStorageRemountProbeFailed, Message: "a trial mount with the new options failed: " + probe.Message,
			Params: map[string]any{"reason": probe.Reason, "detail": probe.Message}}
	}
	if e, mounted := m.mountAt(path); mounted {
		if reason, msg := heldByAnother(e, sp); reason != "" {
			return Status{}, &proto.RPCError{Code: proto.ErrorStorageRemountUmountFailed, Message: msg, Params: map[string]any{"detail": msg}}
		}
		out, cmdErr, err := m.runUmount(ctx, storageKey(sp.ID), path)
		if err != nil || cmdErr != nil {
			detail := "umount did not return"
			if err == nil {
				detail = truncate(strings.TrimSpace(string(out)), 200)
				if detail == "" {
					detail = cmdErr.Error()
				}
			}
			log.Warn("storagemount: remount left the old mount in place: umount failed", "detail", detail)
			return Status{}, &proto.RPCError{Code: proto.ErrorStorageRemountUmountFailed, Message: "the old mount could not be taken off: " + detail,
				Params: map[string]any{"detail": detail}}
		}
		m.forgetMount(path)
	}
	st := Status{ID: sp.ID, Path: sp.Path}
	res, err := m.runMount(ctx, storageKey(sp.ID), sp.Export, sp.Path, opts, true)
	if err == nil && (res.err != nil || res.timedOut) {
		reason, msg := mountFailure(res, m.o.MountTimeout)
		err = &mountError{reason: reason, msg: msg}
	}
	if err != nil {
		reason, msg := ReasonUnreachable, err.Error()
		var me *mountError
		if errors.As(err, &me) {
			reason, msg = me.reason, me.msg
		}
		log.Warn("storagemount: remount took the old mount off but the new mount failed", "reason", reason, "detail", msg)
		return failWith(st, reason, msg), &proto.RPCError{Code: proto.ErrorStorageRemountMountFailed, Message: "the new mount failed: " + msg,
			Params: map[string]any{"reason": reason, "detail": msg}}
	}
	log.Info("storagemount: remounted", "export", sp.Export, "options", opts)
	// The check adopts the new mount as its own (its record names the
	// options) and, for nfs_cache, fills in the cache.
	st, _ = m.reconcileSpec(ctx, sp)
	return st, nil
}

type mountError struct{ reason, msg string }

func (e *mountError) Error() string { return e.msg }

func remountBusy(holder string) error {
	return &proto.RPCError{Code: proto.ErrorStorageRemountBusy, Message: holder + " holds the storages; try again later"}
}
