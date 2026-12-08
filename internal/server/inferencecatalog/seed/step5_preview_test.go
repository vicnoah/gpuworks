package seed

import (
	"context"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/server/chipmatch"
	"gpuworks.ai/gpuworks/internal/server/placement"
)

// The Step-5-Preview NVFP4 recipe was measured on 4x B300 under runveil
// with vLLM 0.34.0. These facts are what that run used; changing one means
// measuring again.
func TestStep5PreviewKeepsTheMeasuredTP4Recipe(t *testing.T) {
	model, spec := catalogSpec(t, "stepfun-ai/step-5-preview", "nvfp4-vllm-nvidia-blackwell-tp4")

	if spec.Image != "gpuworks/gpuworks-runner:cuda13.0-vllm0.34.0-r1" || spec.Engine != "vllm" {
		t.Fatalf("image/engine = %s/%s, want the vLLM 0.34.0 runner the run used", spec.Image, spec.Engine)
	}
	want := map[string]string{
		"huggingface": "bc246cc2848e17b37f377eda8fd825c5b3018d1f",
		"modelscope":  "5fe77e0bdc9b24d8e08a3608ead6d695b4f1684d",
	}
	if len(spec.Weights.Sources) != len(want) {
		t.Fatalf("sources = %+v, want Hugging Face and ModelScope", spec.Weights.Sources)
	}
	for _, source := range spec.Weights.Sources {
		if source.RepoID != "stepfun-ai/Step-5-Preview-NVFP4" || source.Revision != want[source.Provider] {
			t.Fatalf("source %+v is not the pinned NVFP4 snapshot", source)
		}
	}
	if spec.Weights.Quantization != "nvfp4" || spec.WeightBytes != 394175692861 {
		t.Fatalf("quantization/bytes = %s/%d", spec.Weights.Quantization, spec.WeightBytes)
	}
	if got := model.KVBytesPerToken["vllm"]; got != 96837 {
		t.Fatalf("kv_bytes_per_token.vllm = %d, want the measured 96837", got)
	}

	for _, pair := range [][2]string{
		{"--max-model-len", "320000"},
		{"--max-num-seqs", "64"},
		{"--spec-method", "mtp"},
		{"--spec-tokens", "3"},
		{"--reasoning-parser", "step5"},
		{"--tool-call-parser", "step5"},
	} {
		if !containsArgumentPair(spec.Args, pair[0], pair[1]) {
			t.Errorf("args %v lack %s %s", spec.Args, pair[0], pair[1])
		}
	}
	// MegaMoE (TEP4) was slower than TP4 on the measured loads, and under
	// runveil it only starts with TMPDIR moved off the container's /tmp.
	joined := strings.Join(spec.Args, " ")
	for _, flag := range []string{"--enable-expert-parallel", "--moe-backend", "--tensor-parallel-size"} {
		if strings.Contains(joined, flag) {
			t.Errorf("args carry %s; the recipe is plain TP4 and the platform injects the degree", flag)
		}
	}

	for _, card := range []struct {
		name string
		want bool
	}{{"B300 SXM6 AC", true}, {"NVIDIA B200", true}, {"H200", false}, {"GB300", false}} {
		match := chipmatch.Evaluate(chipmatch.GPU{Vendor: accelerator.VendorNVIDIA, Name: card.name}, chipmatch.Predicate{Vendor: spec.GPUs.Vendor, Name: spec.GPUs.Name})
		if match.Matched != card.want {
			t.Errorf("match %q = %v, want %v", card.name, match.Matched, card.want)
		}
	}
	accepted, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{Count: 4, MinMemoryGiB: 268})
	if err != nil || accepted.Reason != "" {
		t.Fatalf("4 cards: %+v %v", accepted, err)
	}
	for _, count := range []int{1, 2, 8} {
		rejected, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{Count: count, MinMemoryGiB: 268})
		if err != nil || rejected.Reason == "" {
			t.Errorf("%d cards accepted: %+v %v", count, rejected, err)
		}
	}
}
