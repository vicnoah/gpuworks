package seed

import (
	"context"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/placement"
)

// Strata uses the cards the platform assigns: its resolver accepts any card
// count whose every card has the 12 GiB the engine needs, and pins no count
// or degree of its own, so a deployment that selects two cards gets two
// (the entrypoint passes them on as --gpus).
func TestStrataProfileRunsOnTheAssignedCards(t *testing.T) {
	_, spec := catalogSpec(t, "ista-daslab/qwen3.8-flash-next-strata", "iq2xs-strata-nvidia-single-gpu")
	resolve := func(count int, memoryGiB float64) placement.Result {
		t.Helper()
		names := make([]string, count)
		memories := make([]float64, count)
		for index := range names {
			names[index], memories[index] = "NVIDIA GeForce RTX 4090 D", memoryGiB
		}
		result, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{
			Count: count, Vendor: "nvidia", Names: names, MemoriesGiB: memories, MinMemoryGiB: memoryGiB,
		})
		if err != nil {
			t.Fatalf("count=%d memory=%v: %v", count, memoryGiB, err)
		}
		return result
	}
	for _, count := range []int{1, 2, 4, 8} {
		result := resolve(count, 24)
		if result.Reason != "" {
			t.Fatalf("%d cards of 24 GiB rejected: %s", count, result.Reason)
		}
		for _, pinned := range []string{"GPU_COUNT", "TP_SIZE"} {
			if value, ok := result.Variables[pinned]; ok {
				t.Errorf("%d cards: the resolver pins %s=%v instead of using the assigned cards", count, pinned, value)
			}
		}
	}
	if result := resolve(2, 11); result.Reason == "" {
		t.Error("cards below 12 GiB are accepted")
	}
	// The template, not the platform's weight-based estimate, states what a
	// card must hold: Strata tiers its 63 GiB of experts across VRAM, RAM and
	// SSD, so admission is the 12 GiB the engine declares on each card. The
	// contract lives in the resolver, so it travels with every copy of the
	// template, and the spec carries no runtime_weight_bytes stand-in for it.
	if result := resolve(1, 48); result.GPUMemoryMiBPerDevice != 12288 {
		t.Errorf("per-card admission contract = %d MiB, want 12288", result.GPUMemoryMiBPerDevice)
	}
	if spec.RuntimeWeightBytes != 0 {
		t.Errorf("runtime_weight_bytes = %d; the admission line belongs to the resolver", spec.RuntimeWeightBytes)
	}
}

// The Strata 0.2 profiles state the context and the batch slots they start
// with, from the assigned cards: Strata's own default context for the smallest
// card; one slot on a single card under 40 GiB, where slots cost the DFlash2
// drafter more than they bring; elsewhere setup's recommendation rule (an
// expert cache of every card's memory less 5 GiB that still holds half the
// experts beside the slots, which take at most a fifth of it, up to 4).
func TestStrata02ProfilesFitContextAndSlotsToTheCards(t *testing.T) {
	type want struct{ context, parallel int64 }
	cases := []struct {
		count  int
		memory float64
		want   map[string]want
	}{
		// RTX 2080 Ti 22 GB: 17 GiB of cache is short of every threshold.
		{1, 22, map[string]want{"q2-0-strata-nvidia": {131072, 1}, "iq2xs-strata-nvidia": {131072, 1}, "iq3-s-strata-nvidia": {131072, 1}}},
		// RTX 3090 / 4090 24 GB and RTX 5090 32 GB alone: one slot keeps DFlash2.
		{1, 24, map[string]want{"q2-0-strata-nvidia": {131072, 1}, "iq2xs-strata-nvidia": {131072, 1}, "iq3-xxs-strata-nvidia": {131072, 1}}},
		{1, 31.8, map[string]want{"q2-0-strata-nvidia": {131072, 1}, "iq2xs-strata-nvidia": {131072, 1}, "iq3-s-strata-nvidia": {131072, 1}}},
		// 48 GB cards (RTX 4090 48G, Quadro RTX 8000 46 GB).
		{1, 46, map[string]want{"q2-0-strata-nvidia": {131072, 4}, "iq3-s-strata-nvidia": {131072, 4}}},
		// Two cards split the layers (no DFlash2 there) and add up their caches.
		{2, 24, map[string]want{"iq2xs-strata-nvidia": {131072, 4}, "iq3-s-strata-nvidia": {131072, 4}}},
		// 40 GiB: room for the slots beside the experts, IQ3_S included.
		{1, 40, map[string]want{"q2-0-strata-nvidia": {131072, 4}, "iq3-s-strata-nvidia": {131072, 4}}},
		// 16 GB and 12 GB cards: Strata's shorter defaults, one request at a time.
		{1, 16, map[string]want{"q2-0-strata-nvidia": {65536, 1}}},
		{2, 16, map[string]want{"q2-0-strata-nvidia": {65536, 1}}},
		{1, 12, map[string]want{"q2-0-strata-nvidia": {32768, 1}}},
	}
	for _, tc := range cases {
		for name, w := range tc.want {
			_, spec := catalogSpec(t, "ista-daslab/qwen3.8-flash-next-strata", name)
			memories := make([]float64, tc.count)
			for i := range memories {
				memories[i] = tc.memory
			}
			result, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{
				Count: tc.count, Vendor: "nvidia", MemoriesGiB: memories, MinMemoryGiB: tc.memory,
			})
			if err != nil || result.Reason != "" {
				t.Fatalf("%s on %dx%v GiB: err=%v reason=%q", name, tc.count, tc.memory, err, result.Reason)
			}
			if result.GPUMemoryMiBPerDevice != 12288 {
				t.Errorf("%s: admission %d MiB, want the engine's 12288", name, result.GPUMemoryMiBPerDevice)
			}
			got := want{toInt(t, result.Variables["STRATA_CONTEXT"]), toInt(t, result.Variables["STRATA_PARALLEL"])}
			if got != w {
				t.Errorf("%s on %dx%v GiB: context/parallel = %v, want %v", name, tc.count, tc.memory, got, w)
			}
		}
	}
	_, spec := catalogSpec(t, "ista-daslab/qwen3.8-flash-next-strata", "q2-0-strata-nvidia")
	if result, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{
		Count: 1, Vendor: "nvidia", MemoriesGiB: []float64{11}, MinMemoryGiB: 11,
	}); err != nil || result.Reason == "" {
		t.Errorf("an 11 GiB card is accepted: %v %+v", err, result)
	}
}

func toInt(t *testing.T, value any) int64 {
	t.Helper()
	switch v := value.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	}
	t.Fatalf("variable %v (%T) is not a number", value, value)
	return 0
}

// Every Strata 0.2 profile launches the image's adapter: the callable engine
// would otherwise run gpuworks-callable, which the image does not have.
func TestStrata02ProfilesLaunchTheAdapter(t *testing.T) {
	for _, tc := range []struct{ model, spec string }{
		{strataModelID, "iq2xs-strata-nvidia"}, {strataModelID, "q2-0-strata-nvidia"},
		{strataModelID, "iq3-xxs-strata-nvidia"}, {strataModelID, "iq3-s-strata-nvidia"},
		{"strata-engine/inkling-2-mini-strata", "sq15-strata-nvidia"},
		{"strata-engine/inkling-2-mini-strata", "sq10-strata-nvidia"},
		{"strata-engine/inkling-2-mini-strata", "sq20-strata-nvidia"},
		{"strata-engine/hy4-flash-strata", "sq64-strata-nvidia"},
		{"strata-engine/hy4-flash-strata", "sq96-strata-nvidia"},
		{"strata-engine/hy4-flash-strata", "sq128-strata-nvidia"},
	} {
		_, spec := catalogSpec(t, tc.model, tc.spec)
		engine, err := deploy.SelectEngine(spec.Engine)
		if err != nil {
			t.Fatal(err)
		}
		launch, err := deploy.ResolveLaunch(deploy.ResolveLaunchInput{
			Engine: engine, Entrypoint: spec.Entrypoint, APIContract: spec.API,
			Params:             deploy.Params{ModelPath: "/model", APIPort: 30000, ServedName: "my-model", TemplateArgs: spec.Args, TemplateEnv: spec.Env},
			PlacementVariables: map[string]any{"STRATA_CONTEXT": 131072, "STRATA_PARALLEL": 4},
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.spec, err)
		}
		if !slices.Contains(launch.Argv, "--served-model-name") || !slices.Contains(launch.Argv, "my-model") {
			t.Errorf("%s argv %v does not hand the served name to the adapter", tc.spec, launch.Argv)
		}
		if len(launch.Entrypoint) != 1 || launch.Entrypoint[0] != strataAdapter {
			t.Errorf("%s launches %v, want %s", tc.spec, launch.Entrypoint, strataAdapter)
		}
	}
}

// Hy4-Flash's packs carry the vocabulary inside and its repository has no
// tokenizer.json, so the evaluation's automatic tokenizer needs the template's
// declaration: Tencent's file at a pinned commit, byte-identical to the one
// Strata exports from the pack.
func TestHy4FlashProfilesDeclareAPinnedTokenizer(t *testing.T) {
	const want = "ms://Tencent-Hunyuan/Hy4-flash@6a5a77a4280af99097fbe3a4f0fb7405c8796628"
	for _, name := range []string{"sq64-strata-nvidia", "sq96-strata-nvidia", "sq128-strata-nvidia"} {
		_, spec := catalogSpec(t, "strata-engine/hy4-flash-strata", name)
		if spec.API == nil || spec.API.TokenizerRef != want {
			t.Errorf("%s tokenizer_ref = %v, want %s", name, spec.API, want)
		}
	}
}
