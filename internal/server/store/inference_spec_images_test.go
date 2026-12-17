package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// The specs' images and image sources are read in one query whatever the
// number of keys, by the inference_specs index; a key whose spec is gone, or
// that names another source of the same template, is absent.
func TestTemplateSpecImagesReadsManySpecsInOneQuery(t *testing.T) {
	st := openObservationStore(t)
	a := observationModel("org/a", "")
	a.Specs[0].Image = "vllm/vllm-openai:v0.10.1"
	a.Specs[0].ImageSources = `["quay.io/vllm/vllm-openai:v0.10.1"]`
	b := observationModel("org/b", "")
	if err := st.ImportUserInferenceCatalog([]InferenceModel{a, b}, false); err != nil {
		t.Fatal(err)
	}
	rowA, err := st.InferenceModelByModelID("org/a")
	if err != nil {
		t.Fatal(err)
	}
	rowB, err := st.InferenceModelByModelID("org/b")
	if err != nil {
		t.Fatal(err)
	}
	keyA := TemplateSpecKey{TemplateID: rowA.ID, Source: "user", Name: "general"}
	keyB := TemplateSpecKey{TemplateID: rowB.ID, Source: "user", Name: "general"}
	otherSource := TemplateSpecKey{TemplateID: rowA.ID, Source: "upstream", Name: "general"}
	gone := TemplateSpecKey{TemplateID: rowB.ID + 100, Source: "user", Name: "general"}
	got, err := st.TemplateSpecImages([]TemplateSpecKey{keyA, keyB, otherSource, gone, keyA})
	if err != nil {
		t.Fatal(err)
	}
	want := map[TemplateSpecKey]TemplateSpecImage{
		keyA: {Image: "vllm/vllm-openai:v0.10.1", ImageSources: `["quay.io/vllm/vllm-openai:v0.10.1"]`},
		keyB: {Image: "img"},
	}
	if len(got) != len(want) || got[keyA] != want[keyA] || got[keyB] != want[keyB] {
		t.Fatalf("spec images = %+v, want %+v", got, want)
	}
	if empty, err := st.TemplateSpecImages(nil); err != nil || len(empty) != 0 {
		t.Fatalf("no keys = %+v, %v", empty, err)
	}
	plan := explainPlan(t, st, "SELECT model_id, source, name, image, image_sources FROM inference_specs WHERE model_id IN (1, 2)")
	if !strings.Contains(plan, "USING INDEX") {
		t.Fatalf("batched spec image plan = %s", plan)
	}
}

// A snapshot is replaced only over the one the caller read: one another write
// changed meanwhile stays as that write left it (ErrStateChanged), a gone
// deployment or another tenant's is ErrNotFound, a deployment being deleted
// takes no write (ErrStateChanged), and a replacement announces the
// deployment.
func TestSetDeploymentCatalogSelectionWritesOnlyOverTheSnapshotItRead(t *testing.T) {
	st := openObservationStore(t)
	const read = `{"template_id":3,"spec_name":"general","image_sources":["a"]}`
	dep, err := st.CreateDeployment(&Deployment{Name: "d", ServedName: "d", Engine: "vllm", State: DeployActive, CatalogSelectionSnapshot: read})
	if err != nil {
		t.Fatal(err)
	}
	sub := st.Bus.Subscribe(4, "deployment")
	defer sub.Close()

	const refreshed = `{"template_id":3,"spec_name":"general","image_sources":["b"]}`
	tenant := st.InTenant(DefaultTenantID)
	if err := st.InTenant(DefaultTenantID+1).SetDeploymentCatalogSelection(dep.ID, read, refreshed); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another tenant's deployment: err = %v, want ErrNotFound", err)
	}
	if err := tenant.SetDeploymentCatalogSelection(dep.ID, read, refreshed); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-sub.C():
		if ev.Key != uintKey(dep.ID) {
			t.Fatalf("event key = %q", ev.Key)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the replacement announced nothing")
	}
	if err := tenant.SetDeploymentCatalogSelection(dep.ID, read, `{"stale":true}`); !errors.Is(err, ErrStateChanged) {
		t.Fatalf("write over a snapshot that changed: err = %v, want ErrStateChanged", err)
	}
	stored, err := st.GetDeployment(dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.CatalogSelectionSnapshot != refreshed {
		t.Fatalf("snapshot = %s, want %s", stored.CatalogSelectionSnapshot, refreshed)
	}
	if err := tenant.SetDeploymentCatalogSelection(dep.ID+100, read, refreshed); !errors.Is(err, ErrNotFound) {
		t.Fatalf("gone deployment: err = %v, want ErrNotFound", err)
	}
	if err := st.SetDeploymentState(dep.ID, DeployDeleting); err != nil {
		t.Fatal(err)
	}
	if err := tenant.SetDeploymentCatalogSelection(dep.ID, refreshed, read); !errors.Is(err, ErrStateChanged) {
		t.Fatalf("deployment being deleted: err = %v, want ErrStateChanged", err)
	}
	if stored, err := st.GetDeployment(dep.ID); err != nil || stored.CatalogSelectionSnapshot != refreshed {
		t.Fatalf("deployment being deleted: snapshot = %+v, %v; want it unchanged", stored, err)
	}
}
