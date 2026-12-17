package store

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
)

// DeleteModels decides every model as DeleteModel decides one and deletes the
// ones it can in one transaction: a referenced, a cache-pending and a missing
// model are reported as such and leave the deleted ones deleted, each outcome
// once per id in ascending order, and only the deleted models are announced.
func TestDeleteModelsReportsEachModelAndKeepsTheOthersDeleted(t *testing.T) {
	s := newTestStore(t)
	model := func(name string) *Model {
		t.Helper()
		m, err := s.UpsertModel(&Model{Source: "huggingface", SourceID: "org/" + name, Revision: "main", Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	free, kept, pending, idle := model("free"), model("kept"), model("pending"), model("idle")
	unnamed, err := s.UpsertModel(&Model{Source: "local", SourceID: "shard-3", Revision: "main"})
	if err != nil {
		t.Fatal(err)
	}
	live, err := s.CreateDeployment(&Deployment{Name: "live", ServedName: "live", ModelID: kept.ID, State: DeployActive})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Create(&Instance{TenantID: DefaultTenantID, UUID: "live-1", DeploymentID: live.ID, State: proto.InstRunning}).Error; err != nil {
		t.Fatal(err)
	}
	stopped, err := s.CreateDeployment(&Deployment{Name: "stopped", ServedName: "stopped", ModelID: idle.ID, State: DeployStopped})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Create(&ModelFile{ModelID: pending.ID, NodeID: 1, StorageID: 1, State: proto.MFDeleting}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB().Create(&ModelFile{ModelID: free.ID, NodeID: 1, StorageID: 1, State: proto.MFPresent}).Error; err != nil {
		t.Fatal(err)
	}
	sub := s.Bus.Subscribe(16, "model")
	defer sub.Close()

	const missing = 9999
	out, err := s.DeleteModels([]uint{missing, idle.ID, unnamed.ID, pending.ID, kept.ID, free.ID, free.ID}, false, PlatformProcess)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []uint{free.ID, kept.ID, pending.ID, idle.ID, unnamed.ID, missing}
	slices.Sort(wantIDs)
	gotIDs := make([]uint, len(out))
	byID := map[uint]ModelDeletion{}
	for i, o := range out {
		gotIDs[i], byID[o.ID] = o.ID, o
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("outcome ids = %v, want each id once in order %v", gotIDs, wantIDs)
	}
	var refused *InUseError
	if o := byID[kept.ID]; !errors.As(o.Err, &refused) || refused.Code != "MODEL_IN_USE" || deletableWith(refused) || o.Name != "kept" {
		t.Fatalf("kept = %+v", o)
	}
	// Without the opt-in a stopped deployment still keeps its model.
	if o := byID[idle.ID]; !errors.As(o.Err, &refused) || !deletableWith(refused) || referrerIDs(refused, "deployment")[0] != stopped.ID {
		t.Fatalf("idle = %+v", o)
	}
	if o := byID[pending.ID]; !errors.Is(o.Err, ErrCacheDeletionPending) {
		t.Fatalf("pending = %+v", o)
	}
	if o := byID[missing]; !errors.Is(o.Err, ErrNotFound) || o.Name != "" {
		t.Fatalf("missing = %+v", o)
	}
	for _, m := range []*Model{free, unnamed} {
		if o := byID[m.ID]; o.Err != nil {
			t.Fatalf("model %d = %+v", m.ID, o)
		}
		if _, err := s.GetModel(m.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("model %d still there: %v", m.ID, err)
		}
	}
	if o := byID[unnamed.ID]; o.Name != "shard-3" {
		t.Fatalf("an unnamed model is named %q, want its source id", o.Name)
	}
	var files int64
	if err := s.DB().Model(&ModelFile{}).Where("model_id = ?", free.ID).Count(&files).Error; err != nil || files != 0 {
		t.Fatalf("free's file rows = %d, %v", files, err)
	}
	for _, m := range []*Model{kept, pending, idle} {
		if _, err := s.GetModel(m.ID); err != nil {
			t.Fatalf("refused model %d gone: %v", m.ID, err)
		}
	}
	announced := map[string]bool{}
	deadline := time.After(2 * time.Second)
	for len(announced) < 2 {
		select {
		case ev := <-sub.C():
			announced[ev.Key] = true
		case <-deadline:
			t.Fatalf("announced %v, want the two deleted models", announced)
		}
	}
	if !announced[uintKey(free.ID)] || !announced[uintKey(unnamed.ID)] {
		t.Fatalf("announced %v", announced)
	}

	// With the opt-in the stopped deployment goes with its model; deleting
	// the same ids again finds the deleted ones gone.
	again, err := s.DeleteModels([]uint{idle.ID, free.ID}, true, PlatformProcess)
	if err != nil {
		t.Fatal(err)
	}
	if again[0].ID != free.ID || !errors.Is(again[0].Err, ErrNotFound) {
		t.Fatalf("free again = %+v", again[0])
	}
	if again[1].Err != nil || len(again[1].Deployments) != 1 || again[1].Deployments[0].ID != stopped.ID {
		t.Fatalf("idle with its deployment = %+v", again[1])
	}
	if _, err := s.GetDeployment(stopped.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stopped deployment still there: %v", err)
	}
	if out, err := s.DeleteModels(nil, false, PlatformProcess); err != nil || len(out) != 0 {
		t.Fatalf("no ids = %+v, %v", out, err)
	}
}

// A model that fails while it is being deleted is rolled back to its
// savepoint, the deployments deleted with it included, and the models around
// it stay deleted.
func TestDeleteModelsRollsBackOnlyTheModelThatFailed(t *testing.T) {
	s := newTestStore(t)
	var ids []uint
	var victimDep uint
	for i, name := range []string{"before", "victim", "after"} {
		m, err := s.UpsertModel(&Model{Source: "huggingface", SourceID: "org/" + name, Revision: "main", Name: name})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
		dep, err := s.CreateDeployment(&Deployment{Name: name, ServedName: name, ModelID: m.ID, State: DeployStopped})
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			victimDep = dep.ID
		}
	}
	// The victim's row is found gone after its deployment was deleted: the
	// statement ran, so only the savepoint can bring the deployment back.
	const hook = "test:victim_model_delete"
	if err := s.DB().Callback().Delete().After("gorm:delete").Register(hook, func(tx *gorm.DB) {
		if tx.Statement.Table == "models" && slices.Contains(tx.Statement.Vars, any(ids[1])) {
			tx.RowsAffected = 0
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.DB().Callback().Delete().Remove(hook) })

	out, err := s.DeleteModels(ids, true, PlatformProcess)
	if err != nil {
		t.Fatal(err)
	}
	if out[0].Err != nil || out[2].Err != nil || !errors.Is(out[1].Err, ErrNotFound) {
		t.Fatalf("outcomes = %+v", out)
	}
	for i, id := range ids {
		_, err := s.GetModel(id)
		if gone := errors.Is(err, ErrNotFound); gone != (i != 1) {
			t.Fatalf("model %d gone = %v (%v)", id, gone, err)
		}
	}
	if _, err := s.GetDeployment(victimDep); err != nil {
		t.Fatalf("the failed model's deployment was not rolled back: %v", err)
	}
	if got := fmt.Sprint(len(out[1].Deployments)); got != "0" {
		t.Fatalf("a rolled back model reports %s deleted deployments", got)
	}
}
