package deployment

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A template spec's container limits are the template layer (ADR 0121). The
// snapshot a create stores keeps them, -1 included, so later launches resolve
// against the limits the deployment was created with, not the spec's current
// row; the encoded snapshot carries them under their own keys.
func TestTemplateSnapshotKeepsTheSpecResourceLimits(t *testing.T) {
	selection := templateSelection{
		Model: &store.InferenceModel{ModelID: "acme/limits"},
		Spec:  &store.InferenceSpecRow{Name: "limited", Source: "upstream", GPUs: `{"vendor":"nvidia","count":1}`, CPULimitMillis: -1, MemoryLimitBytes: 96 << 30},
	}
	snapshot := snapshotTemplateSelection(selection, "img:1")
	if got := snapshot.ResourceLayer(); got != (deploy.ResourceLayer{CPUMillis: -1, MemoryBytes: 96 << 30}) {
		t.Fatalf("snapshot limits = %+v", got)
	}
	encoded, err := snapshot.Encode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := deploy.DecodeCatalogSelection(encoded)
	if err != nil || decoded.ResourceLayer() != snapshot.ResourceLayer() || len(decoded.Extra) != 0 {
		t.Fatalf("decoded = %+v (extra %v), %v", decoded.ResourceLayer(), decoded.Extra, err)
	}
	// A snapshot written before the keys existed reads 0: inherit.
	old, err := deploy.DecodeCatalogSelection([]byte(`{"template_id":1,"spec_name":"limited","engine":"vllm","shm_bytes":1024}`))
	if err != nil || old.ResourceLayer() != (deploy.ResourceLayer{}) {
		t.Fatalf("old snapshot limits = %+v, %v", old.ResourceLayer(), err)
	}
}
