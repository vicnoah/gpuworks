package modelmeta

import (
	"testing"

	"gpuworks.ai/gpuworks/pkg/modelrepo"
)

// strata-engine/Inkling-2-Mini-Strata holds Strata's native .strata packs and
// no safetensors, bin or GGUF file: it is weighed by the packs, not counted as
// weightless.
func TestSelectWeightFilesWeighsStrataPacks(t *testing.T) {
	files := []modelrepo.File{
		{Path: "Inkling-2-Mini-SQ-10.strata", Size: 10471526400},
		{Path: "Inkling-2-Mini-SQ-15.strata", Size: 14348316672},
		{Path: "Inkling-2-Mini-Vision-v2.strata", Size: 636551168},
		{Path: "config.json", Size: 2722},
		{Path: "tokenizer.json", Size: 26178678},
		{Path: "README.md", Size: 18505},
	}
	got := selectWeightFiles(files)
	var total int64
	for _, f := range got {
		total += f.Size
	}
	if len(got) != 3 || total != 10471526400+14348316672+636551168 {
		t.Fatalf("selected %+v (%d bytes), want the three packs", got, total)
	}
	// Safetensors still win where a repository has both.
	both := append([]modelrepo.File{{Path: "model.safetensors", Size: 7}}, files...)
	if got := selectWeightFiles(both); len(got) != 1 || got[0].Path != "model.safetensors" {
		t.Fatalf("with safetensors: %+v", got)
	}
}
