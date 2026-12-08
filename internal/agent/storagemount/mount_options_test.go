package storagemount

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/storagerules"
)

// A storage this agent mounted reports the options it passed to mount -o,
// the storage's options with the shared defaults, and keeps reporting them
// once it only adopts its own mount: a change of the storage's options does
// not reach a mount that is already there (ADR 0116 decision 1). A restart
// reads them back from the state file.
func TestReconcileNFSReportsTheOptionsItMountedWith(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/models"] = fakeExport{}
	state := e.path("state/mounts.json")
	m := e.manager(func(o *Options) { o.StateFile = state })
	sp := e.nfsSpec(7, "models", "nas:/models")
	sp.MountOptions = "vers=4.1,hard"

	st := one(t, m, sp)
	wantState(t, st, StateReady, "")
	if st.MountOptions != "rw,vers=4.1,hard,noatime" {
		t.Fatalf("reported options = %q, want what mount -o got", st.MountOptions)
	}

	sp.MountOptions = "vers=4.2"
	st = one(t, m, sp)
	if n := len(e.h.callsTo("mount")); n != 1 || st.MountOptions != "rw,vers=4.1,hard,noatime" {
		t.Fatalf("after the storage's options changed: mount ran %d times, reported %q; want the mount's own options", n, st.MountOptions)
	}

	again := e.manager(func(o *Options) { o.StateFile = state })
	if st := one(t, again, sp); st.MountOptions != "rw,vers=4.1,hard,noatime" {
		t.Fatalf("after a restart the reported options are %q", st.MountOptions)
	}
	if b, err := os.ReadFile(state); err != nil || !strings.Contains(string(b), `"options":"rw,vers=4.1,hard,noatime"`) {
		t.Fatalf("state file = %s %v", b, err)
	}
}

// A mount the agent did not create, a record written before the options were
// kept, and storages the agent never mounts report no options: there is
// nothing of its own to compare.
func TestReconcileReportsNoOptionsForAMountItDidNotMakeWithThem(t *testing.T) {
	e := newEnv(t)
	m := e.manager()

	foreign := e.nfsSpec(1, "foreign", "nas:/foreign")
	if err := os.MkdirAll(foreign.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	e.h.addForeign(foreign.Path, "nas:/foreign")
	if st := one(t, m, foreign); st.State != StateReady || st.MountOptions != "" {
		t.Fatalf("a mount someone else made = %s, options %q", st.State, st.MountOptions)
	}

	// An older agent's state file has no options for its own mount.
	state := e.path("old/mounts.json")
	old := e.nfsSpec(2, "old", "nas:/old")
	if err := os.MkdirAll(old.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	e.h.addForeign(old.Path, "nas:/old")
	if err := os.MkdirAll(filepath.Dir(state), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte(`{"mounts":[{"path":"`+old.Path+`","export":"nas:/old"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	upgraded := e.manager(func(o *Options) { o.StateFile = state })
	if st := one(t, upgraded, old); st.State != StateReady || st.MountOptions != "" {
		t.Fatalf("a mount from before the options were kept = %s, options %q", st.State, st.MountOptions)
	}

	existing := e.nfsSpec(3, "existing", "nas:/foreign")
	existing.Path, existing.Existing = foreign.Path, true
	shared := Spec{ID: 4, Type: TypeSharedDir, Path: e.path("shared")}
	if err := os.MkdirAll(shared.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	local := Spec{ID: 5, Type: TypeLocal, Path: e.path("local")}
	for _, sp := range []Spec{existing, shared, local} {
		if st := one(t, m, sp); st.State != StateReady || st.MountOptions != "" {
			t.Fatalf("%s = %s, options %q", sp.Name+sp.Type, st.State, st.MountOptions)
		}
	}
}

// A storage saved before its options were limited to
// storagerules.MaxMountOptionsLen keeps mounting and probing with them on a
// new node: only saving checks the length (ADR 0116 decision 2). Its options
// are longer than a node's report holds, so it reports none and the server
// says it cannot compare them, rather than comparing a cut-off value.
func TestALegacyStorageWithLongOptionsStillMountsAndReportsNone(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/legacy"] = fakeExport{}
	m := e.manager()
	sp := e.nfsSpec(9, "legacy", "nas:/legacy")
	sp.MountOptions = "clientaddr=" + strings.Repeat("a", storagerules.MaxMountOptionsLen)
	want := "rw," + sp.MountOptions + ",noatime"

	if r := m.Probe(context.Background(), sp); !r.OK {
		t.Fatalf("probe of a legacy storage = %+v", r)
	}
	st := one(t, m, sp)
	wantState(t, st, StateReady, "")
	mounted := false
	for _, call := range e.h.callsTo("mount") {
		if strings.Contains(strings.Join(call, " "), want) {
			mounted = true
		}
	}
	if !mounted {
		t.Fatalf("mount calls %v do not pass the storage's options %q", e.h.callsTo("mount"), want)
	}
	if st.MountOptions != "" {
		t.Fatalf("reported options of %d characters, want none: a report holds %d", len(st.MountOptions), storagerules.MaxEffectiveMountOptionsLen)
	}
}
