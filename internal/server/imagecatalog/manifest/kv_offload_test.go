package manifest

import (
	"strings"
	"testing"
)

func kvManifest(kv *KVOffload) Manifest {
	return Manifest{SchemaVersion: RunnerSchema, CatalogVersion: "v1", Series: []ManifestSeries{{
		Name: "vLLM · DTK", Engine: "vllm", Framework: "dtk", Purpose: "inference",
		Versions: []ManifestVersion{{ImageRef: "gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r2", KVOffload: kv}},
	}}}
}

// A version's KV offload declaration (ADR 0098) uses a closed vocabulary; a
// value outside it is a manifest error, not a declaration nobody reads.
func TestManifestValidatesKVOffloadDeclarations(t *testing.T) {
	for _, kv := range []*KVOffload{
		nil,
		{MemoryTier: "supported", DiskTier: "unsupported", NeedsHMAOff: true},
		{DiskMinKernel: "5.14"},
	} {
		if err := kvManifest(kv).Validate(); err != nil {
			t.Fatalf("%+v: %v", kv, err)
		}
	}
	for _, tc := range []struct {
		kv   *KVOffload
		want string
	}{
		{&KVOffload{MemoryTier: "yes"}, "memory_tier"},
		{&KVOffload{DiskTier: "Supported"}, "disk_tier"},
		{&KVOffload{DiskMinKernel: "5.14.0"}, "disk_min_kernel"},
		{&KVOffload{}, "declares nothing"},
	} {
		err := kvManifest(tc.kv).Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%+v: error = %v, want it to name %s", tc.kv, err, tc.want)
		}
	}
	for _, schema := range []int{3, 4} {
		older := kvManifest(&KVOffload{MemoryTier: "supported"})
		older.SchemaVersion = schema
		if err := older.Validate(); err == nil {
			t.Fatalf("a schema %d manifest cannot carry a KV offload declaration", schema)
		}
	}
}

func TestImportCarriesTheKVOffloadDeclaration(t *testing.T) {
	sink := &importSink{series: map[string]SeriesState{}, images: map[string]ImageState{}}
	m := kvManifest(&KVOffload{MemoryTier: "supported", DiskTier: "unsupported", NeedsHMAOff: true, DiskMinKernel: "5.14"})
	if _, err := ImportOfficial(m, sink, ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	got := sink.imageInputs[0].KVOffload
	if got == nil || *got != (KVOffload{MemoryTier: "supported", DiskTier: "unsupported", NeedsHMAOff: true, DiskMinKernel: "5.14"}) {
		t.Fatalf("declaration = %+v", got)
	}
}
