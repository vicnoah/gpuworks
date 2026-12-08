package planning

import (
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// countDeploymentReads counts the reads of one deployment's row.
func countDeploymentReads(t *testing.T, st *store.Store, id uint) *int {
	t.Helper()
	const name = "test:count_deployment_reads"
	n := new(int)
	err := st.DB().Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		if d, ok := tx.Statement.Dest.(*store.Deployment); ok && d.ID == id {
			*n++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.DB().Callback().Query().Remove(name) })
	return n
}

// A wake that fits reads no row of another sleeper's deployment: its name is
// read only for a refusal that names it (GWKS-686), and its measured residue
// needs no model size. The automation repeats the admission for every waiting
// wake.
func TestAnAdmittedWakeReadsTheOtherSleepersNamesOnlyWhenRefused(t *testing.T) {
	st, node, dep := residueFixture(t, 16<<30, "bfloat16")
	sleepReported(t, st, dep, 900<<20)
	other, err := createDeployment(st, &store.Deployment{Name: "other", ModelID: dep.ModelID, NodeID: node.ID, ServedName: "other", Engine: "vllm", Sleepable: true, State: "active", DesiredSleep: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "other-1", DeploymentID: other.ID, NodeID: node.ID, State: proto.InstRunning, GPUIndexes: "[0]", NNodes: 1, DesiredStateJSON: sleepSpec("other-1", 2)}); err != nil {
		t.Fatal(err)
	}
	otherResidue := func(bytes int64) {
		t.Helper()
		if err := st.UpdateInstanceStatus(proto.InstanceStatus{UUID: "other-1", State: proto.InstRunning, SleepLevel: 2, SleepResidueBytes: bytes}); err != nil {
			t.Fatal(err)
		}
	}
	inst, err := st.InstanceByUUID("residue-1")
	if err != nil {
		t.Fatal(err)
	}
	reads := countDeploymentReads(t, st, other.ID)

	// 1 GiB of the other sleeper leaves room for the 43.2 GiB claim.
	otherResidue(1 << 30)
	*reads = 0
	woken, refused, err := AdmitWake(st, [][]store.Instance{{*inst}}, false)
	if err != nil || len(refused) != 0 || len(woken) != 1 {
		t.Fatalf("wake beside a small residue = woken %d refused %+v err %v", len(woken), refused, err)
	}
	if *reads != 0 {
		t.Fatalf("an admitted wake read the other sleeper's deployment %d times, want none", *reads)
	}

	// 6 GiB does not: the refusal names the other sleeper.
	otherResidue(6 << 30)
	woken, refused, err = AdmitWake(st, [][]store.Instance{{*inst}}, false)
	if err != nil || len(woken) != 0 || len(refused) != 1 {
		t.Fatalf("wake beside a large residue = woken %d refused %+v err %v", len(woken), refused, err)
	}
	s := refused[0].Verdict.Shortfalls
	if len(s) != 1 || len(s[0].Occupants) != 0 || len(s[0].Sleepers) != 1 || s[0].Sleepers[0] != "other" {
		t.Fatalf("refusal shortfalls = %+v, want the other sleeper named and no occupant", s)
	}
}
