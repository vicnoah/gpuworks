package seed

import (
	"context"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/server/chipmatch"
	"gpuworks.ai/gpuworks/internal/server/placement"
)

// Both Amazon Ergo recipes were measured on 8x H200 under runveil with the
// upstream vllm/vllm-openai:amazon-fmr-ergo image. These facts are what those
// runs used; changing one means measuring again.
func TestErgoKeepsTheMeasuredH200Recipes(t *testing.T) {
	for _, tc := range []struct {
		spec      string
		scenario  string
		tp        int
		dp        string
		maxSeqs   string
		memoryMiB int64
	}{
		{spec: "mxfp4-vllm-nvidia-h200-tp8", scenario: "balanced", tp: 8, maxSeqs: "64", memoryMiB: 83968},
		{spec: "mxfp4-vllm-nvidia-h200-dp2-tp4", scenario: "throughput", tp: 4, dp: "2", maxSeqs: "32", memoryMiB: 92160},
	} {
		t.Run(tc.spec, func(t *testing.T) {
			model, spec := catalogSpec(t, "amazon-fmr/ergo", tc.spec)

			if spec.Image != "vllm/vllm-openai:amazon-fmr-ergo" || spec.Engine != "vllm" || spec.Scenario != tc.scenario {
				t.Fatalf("image/engine/scenario = %s/%s/%s", spec.Image, spec.Engine, spec.Scenario)
			}
			wantRevisions := map[string]string{
				"huggingface": "5700ec7df58ec686f71aff5705e640c03aa530f9",
				"modelscope":  "b523c0383b626efdfae9bbf689e7894fc345cebf",
			}
			if len(spec.Weights.Sources) != len(wantRevisions) {
				t.Fatalf("sources = %+v, want Hugging Face and ModelScope", spec.Weights.Sources)
			}
			for _, source := range spec.Weights.Sources {
				if source.RepoID != "Amazon-FMR/Ergo" || source.Revision != wantRevisions[source.Provider] {
					t.Fatalf("source %+v is not the pinned MXFP4 snapshot", source)
				}
			}
			if spec.Weights.Quantization != "mxfp4" || spec.WeightBytes != 626100593969 {
				t.Fatalf("quantization/bytes = %s/%d", spec.Weights.Quantization, spec.WeightBytes)
			}
			if got := model.KVBytesPerToken["vllm"]; got != 96573 {
				t.Fatalf("kv_bytes_per_token.vllm = %d, want the measured 96573", got)
			}

			// The DSpark draft is mounted where --speculative-config points.
			if len(spec.Components) != 2 {
				t.Fatalf("components = %+v, want the target and the DSpark draft", spec.Components)
			}
			draft := spec.Components[1]
			if draft.Role != "speculative_draft" || draft.ModelID != "amazon-fmr/ergo-dspark" || draft.MountPath != "/models/draft" || draft.WeightBytes != 6476239357 {
				t.Fatalf("draft component = %+v", draft)
			}
			for _, source := range draft.Weights.Sources {
				if source.RepoID != "Amazon-FMR/Ergo-dspark" {
					t.Fatalf("draft source %+v", source)
				}
			}
			joined := strings.Join(spec.Args, " ")
			if !strings.Contains(joined, `"method":"dspark","model":"/models/draft","num_speculative_tokens":8`) {
				t.Errorf("args %v lack the DSpark config on the mounted draft", spec.Args)
			}

			for _, pair := range [][2]string{
				{"--max-model-len", "1048576"},
				{"--max-num-seqs", tc.maxSeqs},
				{"--moe-backend", "marlin"},
				{"--all2all-backend", "allgather_reducescatter"},
				{"--attention-backend", "FLASHINFER"},
				{"--reasoning-parser", "ergo"},
				{"--tool-call-parser", "ergo"},
				{"--tool-strict-level", "function"},
			} {
				if !containsArgumentPair(spec.Args, pair[0], pair[1]) {
					t.Errorf("args %v lack %s %s", spec.Args, pair[0], pair[1])
				}
			}
			if !strings.Contains(joined, "--enable-expert-parallel") {
				t.Errorf("args %v lack expert parallelism", spec.Args)
			}
			// The tensor-parallel size lives in the placement resolver only;
			// the platform injects it, so the arguments never state it.
			if strings.Contains(joined, "--tensor-parallel-size") {
				t.Errorf("args %v state the tensor-parallel size; the platform injects it from the placement", spec.Args)
			}
			if tc.dp != "" && !containsArgumentPair(spec.Args, "--data-parallel-size", tc.dp) {
				t.Errorf("args %v lack DP%s", spec.Args, tc.dp)
			} else if tc.dp == "" && strings.Contains(joined, "--data-parallel-size") {
				t.Errorf("args %v state a data-parallel degree", spec.Args)
			}
			if spec.Env["VLLM_USE_RUST_FRONTEND"] != "1" || spec.Env["VLLM_ENGINE_READY_TIMEOUT_S"] != "3600" {
				t.Errorf("env = %v", spec.Env)
			}

			for _, card := range []struct {
				name string
				want bool
			}{{"NVIDIA H200", true}, {"H200 NVL", true}, {"H100 80GB HBM3", false}, {"B300 SXM6 AC", false}, {"H20", false}} {
				match := chipmatch.Evaluate(chipmatch.GPU{Vendor: accelerator.VendorNVIDIA, Name: card.name}, chipmatch.Predicate{Vendor: spec.GPUs.Vendor, Name: spec.GPUs.Name})
				if match.Matched != card.want {
					t.Errorf("match %q = %v, want %v", card.name, match.Matched, card.want)
				}
			}

			// The resolver states the measured per-card need, not the
			// checkpoint over the tensor-parallel size: expert parallelism
			// spreads the experts over all eight cards.
			accepted, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{Count: 8, MinMemoryGiB: 140})
			if err != nil || accepted.Reason != "" {
				t.Fatalf("8 cards: %+v %v", accepted, err)
			}
			if accepted.GPUMemoryMiBPerDevice != tc.memoryMiB || accepted.Variables["TP_SIZE"] != int64(tc.tp) {
				t.Fatalf("8 cards resolved to %+v, want %d MiB and TP%d", accepted, tc.memoryMiB, tc.tp)
			}
			for _, count := range []int{1, 4, 16} {
				rejected, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{Count: count, MinMemoryGiB: 140})
				if err != nil || rejected.Reason == "" {
					t.Errorf("%d cards accepted: %+v %v", count, rejected, err)
				}
			}
		})
	}
}
