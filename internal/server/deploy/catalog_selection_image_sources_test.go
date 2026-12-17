package deploy

import (
	"slices"
	"testing"
)

// A refresh replaces the snapshot's image sources and no other byte of it;
// no sources removes the key, and the setter on a copy leaves the original's
// bytes alone (ADR 0038, 2026-12-09 amendment).
func TestCatalogSelectionSetImageSourcesKeepsTheRestOfTheDocument(t *testing.T) {
	const stored = `{"extra_args":["--dtype","bfloat16"],"image":"vllm/vllm-openai:v0.10.1","image_sources":["quay.io/old/vllm:v0.10.1"],"spec_name":"balanced","template_id":7}`
	original, err := DecodeCatalogSelection([]byte(stored))
	if err != nil {
		t.Fatal(err)
	}
	refreshed := original
	if err := refreshed.SetImageSources([]string{"quay.io/new/vllm:v0.10.1", "swr.example/vllm:v0.10.1"}); err != nil {
		t.Fatal(err)
	}
	encoded, err := refreshed.Encode()
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"extra_args":["--dtype","bfloat16"],"image":"vllm/vllm-openai:v0.10.1","image_sources":["quay.io/new/vllm:v0.10.1","swr.example/vllm:v0.10.1"],"spec_name":"balanced","template_id":7}`
	if string(encoded) != want {
		t.Fatalf("refreshed = %s\nwant      %s", encoded, want)
	}
	if !slices.Equal(refreshed.ImageSources, []string{"quay.io/new/vllm:v0.10.1", "swr.example/vllm:v0.10.1"}) {
		t.Fatalf("typed view = %v", refreshed.ImageSources)
	}
	if kept, err := original.Encode(); err != nil || string(kept) != stored {
		t.Fatalf("the copy's setter rewrote the original: %s, %v", kept, err)
	}

	cleared := original
	if err := cleared.SetImageSources(nil); err != nil {
		t.Fatal(err)
	}
	encoded, err = cleared.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"extra_args":["--dtype","bfloat16"],"image":"vllm/vllm-openai:v0.10.1","spec_name":"balanced","template_id":7}` || cleared.ImageSources != nil {
		t.Fatalf("cleared = %s, typed %v", encoded, cleared.ImageSources)
	}
	if kept, err := original.Encode(); err != nil || string(kept) != stored {
		t.Fatalf("clearing on a copy rewrote the original: %s, %v", kept, err)
	}
}
