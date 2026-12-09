package benchexec

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

type recheckFixture struct {
	st   *store.Store
	exec *Executor
	node *store.Node
	dep  *store.Deployment
}

func newRecheckFixture(t *testing.T) *recheckFixture {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node, err := st.RegisterNode("n1", store.HashToken("n1"), "n1")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{Name: "d", ServedName: "d-served", State: "active", Image: "engine:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "leader", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning, APIPort: 31000, GPUIndexes: `[0]`, Image: "engine:1"}); err != nil {
		t.Fatal(err)
	}
	return &recheckFixture{st: st, exec: New(Deps{Store: st}), node: node, dep: dep}
}

// queued records a queued run of the deployment, with the snapshot a create
// takes.
func (f *recheckFixture) queued(t *testing.T, origin, entry, instance string) *store.BenchmarkRun {
	t.Helper()
	insts, _ := f.st.InstancesForDeployment(f.dep.ID)
	leader := instanceNamed(insts, "leader")
	snapshot, err := TargetSnapshot(f.st, SnapshotInput{TargetKind: "instance", Entry: entry, Model: f.dep.ServedName, LoadOrigin: origin, Deployment: f.dep, Leader: leader, Instances: insts})
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.st.InTenant(store.DefaultTenantID).CreateBenchmarkRun(&store.BenchmarkRun{Name: "q", TargetKind: "instance", DeploymentID: f.dep.ID, InstanceUUID: instance, LoadOrigin: origin, TargetSnapshot: snapshot, State: "queued"}, store.BenchmarkConflictQueue)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestRecheckEndsARunWhoseTargetIsGone(t *testing.T) {
	f := newRecheckFixture(t)
	for name, tc := range map[string]struct {
		mutate func(*store.BenchmarkRun)
		want   *store.BenchmarkTargetGone
	}{
		"deployment deleted": {
			mutate: func(r *store.BenchmarkRun) { r.DeploymentID = 999 },
			want:   &store.BenchmarkTargetGone{What: "deployment", ID: "999"},
		},
		"measured instance removed": {
			mutate: func(r *store.BenchmarkRun) { r.LoadOrigin, r.InstanceUUID = f.node.UUID, "removed" },
			want:   &store.BenchmarkTargetGone{What: "instance", ID: "removed"},
		},
		"load origin node removed": {
			mutate: func(r *store.BenchmarkRun) { r.LoadOrigin = "removed-node" },
			want:   &store.BenchmarkTargetGone{What: "node", ID: "removed-node"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			run := f.queued(t, f.node.UUID, EntryInstance, "leader")
			tc.mutate(run)
			_, gone, err := f.exec.recheck(run)
			if err != nil {
				t.Fatal(err)
			}
			tc.want.RunID = run.ID
			if !reflect.DeepEqual(gone, tc.want) {
				t.Fatalf("gone %+v, want %+v", gone, tc.want)
			}
		})
	}
}

// A load origin node that is only offline is not gone: the run is admitted
// and waits for it, as any run does.
func TestRecheckAdmitsARunWhoseNodeIsOffline(t *testing.T) {
	f := newRecheckFixture(t)
	if err := f.st.DB().Model(&store.Node{}).Where("id = ?", f.node.ID).Update("state", store.NodeStateOffline).Error; err != nil {
		t.Fatal(err)
	}
	run := f.queued(t, f.node.UUID, EntryInstance, "leader")
	admission, gone, err := f.exec.recheck(run)
	if err != nil || gone != nil || admission.TargetSnapshot == "" || len(admission.Warnings) != 0 {
		t.Fatalf("offline origin: admission %+v gone %+v err %v", admission, gone, err)
	}
}

// What changed while the run waited is in the new snapshot and named by a
// warning; an unchanged target gives none.
func TestRecheckSnapshotsAnewAndWarnsOnChange(t *testing.T) {
	f := newRecheckFixture(t)
	run := f.queued(t, "server", EntryGateway, "leader")
	admission, _, err := f.exec.recheck(run)
	if err != nil || len(admission.Warnings) != 0 || admission.InstanceUUID != "" {
		t.Fatalf("unchanged: %+v err %v", admission, err)
	}
	if err := f.st.DB().Model(&store.Instance{}).Where("uuid = ?", "leader").Update("image", "engine:2").Error; err != nil {
		t.Fatal(err)
	}
	admission, _, err = f.exec.recheck(run)
	if err != nil || !reflect.DeepEqual(admission.Warnings, []string{proto.BenchmarkWarningTargetChangedWhileQueued}) {
		t.Fatalf("changed image: %+v err %v", admission, err)
	}
	var now Snapshot
	if err := json.Unmarshal([]byte(admission.TargetSnapshot), &now); err != nil || now.Image != "engine:2" {
		t.Fatalf("snapshot %s err %v, want the image measured now", admission.TargetSnapshot, err)
	}
}

// A gateway run names its deployment's leader only to describe it; when that
// instance was replaced, the run describes the one serving now.
func TestRecheckFollowsAReplacedGatewayLeader(t *testing.T) {
	f := newRecheckFixture(t)
	run := f.queued(t, "server", EntryGateway, "leader")
	if err := f.st.DB().Where("uuid = ?", "leader").Delete(&store.Instance{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.CreateInstance(&store.Instance{UUID: "replacement", DeploymentID: f.dep.ID, NodeID: f.node.ID, State: proto.InstRunning, APIPort: 31001, GPUIndexes: `[0]`, Image: "engine:1"}); err != nil {
		t.Fatal(err)
	}
	admission, gone, err := f.exec.recheck(run)
	if err != nil || gone != nil || admission.InstanceUUID != "replacement" {
		t.Fatalf("replaced leader: %+v gone %+v err %v", admission, gone, err)
	}
}

// A gateway run whose leader is gone with none serving in its place is still
// admitted: it names the leader only to describe the deployment, so it keeps
// the one it named, and whether the gateway answers is the execution's to
// find out.
func TestAGatewayRunWithNoLeaderNowIsAdmittedAsItWas(t *testing.T) {
	f := newRecheckFixture(t)
	run := f.queued(t, "server", EntryGateway, "leader")
	if err := f.st.DB().Where("uuid = ?", "leader").Delete(&store.Instance{}).Error; err != nil {
		t.Fatal(err)
	}
	admission, gone, err := f.exec.recheck(run)
	if err != nil || gone != nil || admission.InstanceUUID != "" {
		t.Fatalf("no leader now: %+v gone %+v err %v", admission, gone, err)
	}
	tm := &term{ctx: t.Context(), writes: f.st.BenchmarkExecutionWrites(t.Context()), executions: map[uint]*execution{}}
	f.exec.admit(tm)
	got, err := f.st.GetBenchmarkRun(run.ID)
	if err != nil || got.State != "pending" || got.AdmittedAt == nil || got.InstanceUUID != "leader" {
		t.Fatalf("admitted with no leader now: %+v err %v", got, err)
	}
}

// A term's admission round with nothing queued reads one count and nothing
// else; with an expired run it ends it.
func TestAdmissionRoundSkipsAnEmptyQueueAndExpires(t *testing.T) {
	f := newRecheckFixture(t)
	tm := &term{ctx: t.Context(), writes: f.st.BenchmarkExecutionWrites(t.Context()), executions: map[uint]*execution{}}
	if f.exec.admit(tm) {
		t.Fatal("an empty queue admitted a server run")
	}
	run := f.queued(t, f.node.UUID, EntryInstance, "leader")
	if err := f.st.DB().Model(&store.BenchmarkRun{}).Where("id = ?", run.ID).Update("created_at", time.Now().Add(-25*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	f.exec.admit(tm)
	got, err := f.st.GetBenchmarkRun(run.ID)
	if err != nil || got.State != "canceled" || got.Error != store.BenchmarkErrorQueueExpired {
		t.Fatalf("expired run: %+v err %v", got, err)
	}
}
