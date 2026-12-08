package storagemount

import (
	"context"
	"os"
	"strings"
	"testing"
)

// A probe tries the export on a temporary directory, but the storage is
// mounted on its own mount point: one an agent in a pod does not share with
// its node, or one another export already holds, fails the first real mount
// whatever the export does. The probe says so before mounting anything, with
// the reason the node would then report, and still leaves the mount point
// alone (GWKS-514).
func TestPodProbeRefusesAMountPointItDoesNotShareWithItsNode(t *testing.T) {
	p := newPodEnv(t, true)
	p.h.exports["nas:/m"] = fakeExport{}
	m := p.manager()
	spec := Spec{Type: TypeNFS, Path: p.path("mnt/m"), Export: "nas:/m"}
	r := m.Probe(context.Background(), spec)
	if r.OK || r.Reason != ReasonNotSharedWithNode {
		t.Fatalf("probe = %+v, want not_shared_with_node", r)
	}
	if !strings.Contains(r.Message, spec.Path) {
		t.Errorf("the message must name the mount point: %q", r.Message)
	}
	if calls := p.h.callsTo("mount"); len(calls) != 0 {
		t.Errorf("nothing may be mounted for a mount point that cannot work: %v", calls)
	}
	if _, err := os.Stat(spec.Path); err == nil {
		t.Error("probe must not create the mount point")
	}
	if l := probeLeftovers(p.env); len(l) != 0 {
		t.Errorf("probe left directories behind: %v", l)
	}
}

func TestPodProbePassesOnAMountPointItSharesWithItsNode(t *testing.T) {
	p := newPodEnv(t, true)
	p.h.exports["nas:/m"] = fakeExport{}
	m := p.manager(func(o *Options) { o.ProbeDir = p.path("vol/probe") })
	spec := Spec{Type: TypeNFS, Path: p.path("vol/m"), Export: "nas:/m"}
	if r := m.Probe(context.Background(), spec); !r.OK {
		t.Fatalf("probe = %+v, want OK on a shared mount point", r)
	}
	if _, err := os.Stat(spec.Path); err == nil {
		t.Error("probe must not create the mount point")
	}
}

func TestProbeRefusesAMountPointAnotherExportHolds(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/models"] = fakeExport{}
	path := e.path("held")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	e.h.addForeign(path, "other:/x")
	m := e.manager()
	r := m.Probe(context.Background(), Spec{Type: TypeNFS, Path: path, Export: "nas:/models"})
	if r.OK || r.Reason != ReasonSourceMismatch || !strings.Contains(r.Message, "other:/x") {
		t.Fatalf("probe = %+v, want source_mismatch naming other:/x", r)
	}
	if calls := e.h.callsTo("mount"); len(calls) != 0 {
		t.Errorf("nothing may be mounted: %v", calls)
	}
}

// The export already mounted on the mount point is what reconcile adopts,
// so the probe goes on to try it.
func TestProbeAcceptsAMountPointTheSameExportHolds(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/models"] = fakeExport{}
	path := e.path("held")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	e.h.addForeign(path, "nas:/models")
	m := e.manager()
	if r := m.Probe(context.Background(), Spec{Type: TypeNFS, Path: path, Export: "nas:/models"}); !r.OK {
		t.Fatalf("probe = %+v, want OK", r)
	}
}

// The node already has a mount on the mount point that the agent in its pod
// cannot see: reconcile refuses to stack another one there, and the probe
// says so without unmounting anything.
func TestPodProbeRefusesAMountPointTheNodeHoldsUnseen(t *testing.T) {
	p := newPodEnv(t, true)
	p.h.exports["nas:/m"] = fakeExport{}
	path := p.path("mnt/m")
	if err := os.MkdirAll(p.onNode(path), 0o755); err != nil {
		t.Fatal(err)
	}
	p.h.addForeign(path, "nas:/m")
	r := p.manager().Probe(context.Background(), Spec{Type: TypeNFS, Path: path, Export: "nas:/m"})
	if r.OK || r.Reason != ReasonNotSharedWithNode || !strings.Contains(r.Message, "does not see that mount") {
		t.Fatalf("probe = %+v, want not_shared_with_node for the unseen node mount", r)
	}
	if len(p.h.calls) != 0 || !p.h.mounted(path) {
		t.Errorf("the node's mount is left alone and nothing runs: calls=%v", p.h.calls)
	}
}

// When the agent cannot read its own mountinfo, the probe cannot judge the
// mount point. It fails with reason other naming mountinfo, as reconcile
// does, and is not mistaken for a missing storage path by the not-exist
// error underneath; nothing is mounted.
func TestProbeThatCannotReadMountinfoFailsAsOther(t *testing.T) {
	e := newEnv(t)
	e.h.exports["nas:/models"] = fakeExport{}
	path := e.path("m")
	m := e.manager(func(o *Options) { o.MountinfoPath = e.path("no-such-mountinfo") })
	r := m.Probe(context.Background(), Spec{Type: TypeNFS, Path: path, Export: "nas:/models"})
	if r.OK || r.Reason != ReasonOther || !strings.Contains(r.Message, "cannot read mountinfo") {
		t.Fatalf("probe = %+v, want reason other naming mountinfo", r)
	}
	if calls := e.h.callsTo("mount"); len(calls) != 0 {
		t.Errorf("nothing may be mounted: %v", calls)
	}
}
