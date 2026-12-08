package storagemount

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

func openHold(path string) (func(), error) { return func() {}, nil }

func remountCode(t *testing.T, err error) string {
	t.Helper()
	var coded *proto.RPCError
	if !errors.As(err, &coded) {
		t.Fatalf("refusal %v is not a coded RPC error", err)
	}
	return coded.Code
}

// A storage mounted with its old options is mounted again with the new ones:
// the trial mount comes first, then the old mount comes off and the new one
// goes on, and the node reports the options it now has (ADR 0116 decision 5).
func TestRemountMountsTheStorageWithItsOptionsNow(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/models"] = fakeExport{}
	m := e.manager()
	sp := e.nfsSpec(1, "models", "nas:/models")
	if st := one(t, m, sp); st.MountOptions != "rw,noatime" {
		t.Fatalf("first mount reported %q", st.MountOptions)
	}
	sp.MountOptions = "vers=4.1"
	var held []string
	st, err := m.Remount(context.Background(), sp, func(path string) (func(), error) {
		held = append(held, path)
		return func() {}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != StateReady || st.MountOptions != "rw,vers=4.1,noatime" {
		t.Fatalf("after the remount: %s %q", st.State, st.MountOptions)
	}
	if len(held) != 1 || held[0] != sp.Path {
		t.Fatalf("held %v, want the mount point once", held)
	}
	mounts := e.h.mountList()
	if len(mounts) != 1 || mounts[0].opts != "rw,vers=4.1,noatime" {
		t.Fatalf("mounts after the remount: %+v", mounts)
	}
	// The trial mount, its unmount, the old mount's unmount, the new mount.
	if n := len(e.h.callsTo("mount")); n != 3 {
		t.Fatalf("mount ran %d times, want the first mount, the trial and the new mount", n)
	}
	if again := one(t, m, sp); again.MountOptions != "rw,vers=4.1,noatime" || len(e.h.callsTo("mount")) != 3 {
		t.Fatalf("the next check reported %q and mounted again", again.MountOptions)
	}
}

// Each refusal before the unmount leaves the old mount as it was: something
// still uses the mount point, or the trial mount with the new options fails.
func TestARefusedRemountLeavesTheOldMount(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/models"] = fakeExport{}
	m := e.manager()
	sp := e.nfsSpec(1, "models", "nas:/models")
	one(t, m, sp)

	inUse := &proto.RPCError{Code: proto.ErrorStorageRemountInUse, Message: "in use"}
	if _, err := m.Remount(context.Background(), sp, func(string) (func(), error) { return nil, inUse }); remountCode(t, err) != proto.ErrorStorageRemountInUse {
		t.Fatalf("in use: %v", err)
	}
	sp.MountOptions = "vers=4.1"
	e.h.exports["nas:/models"] = fakeExport{failOutput: "mount.nfs: Protocol not supported"}
	_, err := m.Remount(context.Background(), sp, openHold)
	if remountCode(t, err) != proto.ErrorStorageRemountProbeFailed {
		t.Fatalf("trial mount failed: %v", err)
	}
	var coded *proto.RPCError
	errors.As(err, &coded)
	if coded.Params["reason"] == "" || coded.Params["detail"] == "" {
		t.Fatalf("a failed trial mount says why: %+v", coded.Params)
	}
	if mounts := e.h.mountList(); len(mounts) != 1 || mounts[0].opts != "rw,noatime" {
		t.Fatalf("the old mount was touched: %+v", mounts)
	}
	if n := len(e.h.callsTo("umount")); n != 0 {
		t.Fatalf("umount ran %d times", n)
	}
}

// A busy mount point is not forced off: the old mount stays and the refusal
// says the unmount failed.
func TestARemountWhoseUnmountFailsKeepsTheOldMount(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/models"] = fakeExport{}
	m := e.manager()
	sp := e.nfsSpec(1, "models", "nas:/models")
	one(t, m, sp)
	e.h.mu.Lock()
	e.h.busy[sp.Path] = true
	e.h.mu.Unlock()
	sp.MountOptions = "vers=4.1"
	_, err := m.Remount(context.Background(), sp, openHold)
	if remountCode(t, err) != proto.ErrorStorageRemountUmountFailed {
		t.Fatalf("busy: %v", err)
	}
	if mounts := e.h.mountList(); len(mounts) != 1 || mounts[0].opts != "rw,noatime" {
		t.Fatalf("mounts: %+v", mounts)
	}
}

// A new mount that fails after the old one came off leaves the storage
// failed, with the reason, until the check mounts it with the new options;
// the old options are not put back.
func TestARemountWhoseNewMountFailsLeavesTheStorageFailed(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/models"] = fakeExport{}
	m := e.manager()
	sp := e.nfsSpec(1, "models", "nas:/models")
	one(t, m, sp)
	sp.MountOptions = "vers=4.1"
	mounts := 0
	e.h.mountHook = func(context.Context) {
		e.h.mu.Lock()
		defer e.h.mu.Unlock()
		if mounts++; mounts == 2 { // the new mount, after the trial
			e.h.exports["nas:/models"] = fakeExport{failOutput: "mount.nfs: Connection timed out"}
		}
	}
	st, err := m.Remount(context.Background(), sp, openHold)
	if remountCode(t, err) != proto.ErrorStorageRemountMountFailed || st.State != StateFailed || st.Reason == "" {
		t.Fatalf("new mount failed: %v, status %+v", err, st)
	}
	if e.h.mounted(sp.Path) {
		t.Fatal("the old mount was put back")
	}
	e.h.mountHook = nil
	e.h.mu.Lock()
	e.h.exports["nas:/models"] = fakeExport{}
	e.h.mu.Unlock()
	if again := one(t, m, sp); again.State != StateReady || again.MountOptions != "rw,vers=4.1,noatime" {
		t.Fatalf("the next check: %s %q", again.State, again.MountOptions)
	}
}

// A storage check that comes while a remount is between its unmount and its
// new mount waits for it, and finds the new mount instead of mounting the
// export a second time (ADR 0116 decision 6).
func TestAStorageCheckDuringARemountDoesNotMountAgain(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/models"] = fakeExport{}
	m := e.manager()
	sp := e.nfsSpec(1, "models", "nas:/models")
	one(t, m, sp)
	sp.MountOptions = "vers=4.1"

	inGap := make(chan struct{})
	checked := make(chan Status, 1)
	var once sync.Once
	mounts := 0
	e.h.mountHook = func(context.Context) {
		e.h.mu.Lock()
		mounts++
		n := mounts
		e.h.mu.Unlock()
		if n != 2 { // the new mount: the old one is off, the new one not on yet
			return
		}
		once.Do(func() {
			go func() { checked <- one(t, m, sp) }()
			close(inGap)
			select {
			case st := <-checked:
				t.Errorf("a storage check ran inside the remount: %+v", st)
			case <-time.After(100 * time.Millisecond):
			}
		})
	}
	if _, err := m.Remount(context.Background(), sp, openHold); err != nil {
		t.Fatal(err)
	}
	<-inGap
	select {
	case st := <-checked:
		if st.State != StateReady || st.MountOptions != "rw,vers=4.1,noatime" {
			t.Fatalf("the check after the remount: %s %q", st.State, st.MountOptions)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the storage check never ran")
	}
	if mounts := e.h.mountList(); len(mounts) != 1 {
		t.Fatalf("mounts: %+v", mounts)
	}
}

// A remount that cannot get the storages within a mount timeout, because a
// check holds them, is refused as busy and touches nothing.
func TestARemountThatCannotGetTheStoragesIsBusy(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/models"] = fakeExport{}
	m := e.manager(func(o *Options) { o.MountTimeout = 50 * time.Millisecond })
	sp := e.nfsSpec(1, "models", "nas:/models")
	one(t, m, sp)
	m.recMu.Lock()
	_, err := m.Remount(context.Background(), sp, func(string) (func(), error) {
		t.Error("the mount point was closed although the remount did not get the storages")
		return func() {}, nil
	})
	m.recMu.Unlock()
	if remountCode(t, err) != proto.ErrorStorageRemountBusy {
		t.Fatalf("busy: %v", err)
	}
	if !strings.Contains(err.Error(), "storage check") {
		t.Fatalf("busy says what holds it: %v", err)
	}
}
