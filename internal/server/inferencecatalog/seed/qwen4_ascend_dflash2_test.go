package seed

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/placement"
)

// The DFlash2 recipe for Qwen4-35B-A3B on Ascend 910B overlays four files of the
// pinned 0-day image: that image registers the dflash method but refuses it for
// this model and gives the drafter no KV bank of its own. The overlay travels as
// one archive unpacked to a directory, and a start script copies each file over
// the image's own source. The installer accepts a target only when it still
// carries the digest the pinned image ships, so an image change fails the start
// instead of running a half-patched engine; the digests below are those anchors,
// and reformatting a shipped file or dropping an anchor fails here.
const (
	qwen4DFlash2Spec     = "w4a8-vllm-ascend-910b-tp2-dflash2"
	qwen4DFlash2Asset    = "assets/qwen4-35b-a3b-dflash2-runtime.tar.gz"
	qwen4DFlash2Install  = qwen4AscendChatDir + "/install.sh"
	qwen4DFlash2DraftID  = "radixark/qwen4-35b-a3b-dflash2"
	qwen4DFlash2DraftRev = "16015839bf4aeba5744c1e8124d600c957d67210"
	qwen4DFlash2MainRev  = "38624b4d86e3a9ee769016d2336d23a7b4851793"
	qwen4DFlash2Spec32   = "w4a8-vllm-ascend-910b-tp2-dflash2-32g"
	qwen4DFlash2Draft    = "/draft"
)

var qwen4DFlash2Overlay = []struct {
	entry    string // path inside the shipped archive
	target   string // path inside the image it replaces
	pristine string // digest the pinned image ships
	patched  string // digest of the overlay
}{
	{
		entry:    "overlay/vllm/vllm/model_executor/models/config.py",
		target:   "/vllm-workspace/vllm/vllm/model_executor/models/config.py",
		pristine: "9cba68e5e63b4e15a62e8bddba5486fac16e81fd920496e6f229508f128fcb5e",
		patched:  "7435d5aa5deebf43c5b1eb80e0e3cfbb4e995a40d724e1d30f84f3eb102de5c4",
	},
	{
		entry:    "overlay/vllm/vllm/models/qwen4_exp/amd/model.py",
		target:   "/vllm-workspace/vllm/vllm/models/qwen4_exp/amd/model.py",
		pristine: "4c4b686cf97d2c5256a2305602d8b585a9f9b60e3a7eac6e0b7d91b2b3fb737e",
		patched:  "89c0c1a2ba9329e67778d95813a6d67f495e725b075e180e86b4c6d2583ebad6",
	},
	{
		entry:    "overlay/vllm-ascend/vllm_ascend/models/qwen4_exp/cache_config.py",
		target:   "/vllm-workspace/vllm-ascend/vllm_ascend/models/qwen4_exp/cache_config.py",
		pristine: "719f216e5bc8e2cd49edbae5377ab6a750b0a6e309b1c68ba22921590677866d",
		patched:  "40c576ee861b4f2b9df1f061dc66e82dc8de6173a0f37607fa155d22c230650a",
	},
	{
		entry:    "overlay/vllm-ascend/vllm_ascend/worker/v2/attn_utils.py",
		target:   "/vllm-workspace/vllm-ascend/vllm_ascend/worker/v2/attn_utils.py",
		pristine: "a4065903535329e1765a4d0a80997ff33d5e53c631773eedd03aa547de9223a5",
		patched:  "9cad448b454d788d7d3fa2129c8f79b3261be639dc8b75e455a05bae0231b419",
	},
}

func TestQwen4AscendDFlash2SpecOverlaysThePinnedImage(t *testing.T) {
	_, spec := catalogSpec(t, qwen4AscendModelID, qwen4DFlash2Spec)
	_, mtp := catalogSpec(t, qwen4AscendModelID, qwen4AscendSpecName)
	if spec.Image != mtp.Image {
		t.Fatalf("DFlash2 runs %q but the overlay was verified against %q", spec.Image, mtp.Image)
	}
	if len(spec.Assets) != 1 {
		t.Fatalf("assets = %+v, want the one runtime archive", spec.Assets)
	}
	asset := spec.Assets[0]
	if asset.File != qwen4DFlash2Asset || asset.UnpackTo != qwen4AscendChatDir {
		t.Errorf("asset = %+v, want %s unpacked to %s", asset, qwen4DFlash2Asset, qwen4AscendChatDir)
	}
	assertAssetMatchesShippedFile(t, spec.Name, asset.File, asset.SHA256, asset.SizeBytes)
	if len(spec.PreStartArgv) != 2 || spec.PreStartArgv[0] != "/bin/bash" || spec.PreStartArgv[1] != qwen4DFlash2Install {
		t.Errorf("pre_start_argv = %v, want /bin/bash %s", spec.PreStartArgv, qwen4DFlash2Install)
	}

	entries := readCatalogArchive(t, asset.File)
	if len(entries) != len(qwen4DFlash2Overlay)+2 {
		t.Fatalf("archive holds %d files, want the chat template, the installer and %d overlay files", len(entries), len(qwen4DFlash2Overlay))
	}
	if digest := fmt.Sprintf("%x", sha256.Sum256(entries[qwen4AscendChatEntry])); digest != qwen4AscendChatSHA {
		t.Errorf("shipped chat template hashes to %s, want the official %s", digest, qwen4AscendChatSHA)
	}
	installer := string(entries["install.sh"])
	// The installer writes each overlay file to /vllm-workspace/<path inside the
	// archive>, so the prefix and every relative path have to be in it.
	if !strings.Contains(installer, "/vllm-workspace/") {
		t.Error("installer does not write into the image's /vllm-workspace")
	}
	for _, file := range qwen4DFlash2Overlay {
		body, ok := entries[file.entry]
		if !ok {
			t.Fatalf("archive is missing %s", file.entry)
		}
		if digest := fmt.Sprintf("%x", sha256.Sum256(body)); digest != file.patched {
			t.Errorf("%s hashes to %s, want %s", file.entry, digest, file.patched)
		}
		relative := strings.TrimPrefix(file.entry, "overlay/")
		if relative == file.entry || !strings.Contains(installer, relative) {
			t.Errorf("installer does not install %s (archive entry %s)", relative, file.entry)
		}
		if !strings.Contains(installer, file.pristine) || !strings.Contains(installer, file.patched) {
			t.Errorf("installer does not pin %s to the image digest %s and the overlay digest %s", file.target, file.pristine, file.patched)
		}
	}
}

func TestQwen4AscendDFlash2SpecMountsTheDraftAndRunsDFlash(t *testing.T) {
	_, spec := catalogSpec(t, qwen4AscendModelID, qwen4DFlash2Spec)

	raw := ""
	for index := 0; index+1 < len(spec.Args); index++ {
		if spec.Args[index] == "--speculative-config" {
			raw = spec.Args[index+1]
		}
	}
	var speculative struct {
		Method string `json:"method"`
		Model  string `json:"model"`
		Tokens int    `json:"num_speculative_tokens"`
	}
	if raw == "" || json.Unmarshal([]byte(raw), &speculative) != nil {
		t.Fatalf("--speculative-config = %q, want a JSON object", raw)
	}
	if speculative.Method != "dflash" || speculative.Model != qwen4DFlash2Draft || speculative.Tokens != 7 {
		t.Errorf("speculative config = %+v, want dflash on %s with 7 draft tokens", speculative, qwen4DFlash2Draft)
	}

	if len(spec.Components) != 2 {
		t.Fatalf("components = %+v, want the primary model and the draft", spec.Components)
	}
	primary, draft := spec.Components[0], spec.Components[1]
	if primary.Role != "primary" || primary.MountPath != "/model" || primary.WeightBytes != spec.WeightBytes {
		t.Errorf("primary component = %+v, want the spec's own weights on /model", primary)
	}
	if draft.Role != "speculative_draft" || draft.ModelID != qwen4DFlash2DraftID || draft.MountPath != qwen4DFlash2Draft {
		t.Errorf("draft component = %+v, want %s mounted on %s", draft, qwen4DFlash2DraftID, qwen4DFlash2Draft)
	}
	if draft.WeightBytes != 790334473 {
		t.Errorf("draft weight_bytes = %d, want the measured 790334473", draft.WeightBytes)
	}
	if len(draft.Weights.Sources) != 1 || draft.Weights.Sources[0].Provider != "modelscope" ||
		draft.Weights.Sources[0].RepoID != "RadixArk/Qwen4-35B-A3B-Dflash2" || draft.Weights.Sources[0].Revision != qwen4DFlash2DraftRev {
		t.Errorf("draft weights = %+v, want the pinned ModelScope revision", draft.Weights.Sources)
	}

	// The draft is a model of its own in the catalog, referenced only as a
	// component: it must exist, and it must not offer recipes of its own.
	catalog, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, model := range catalog.Models {
		if model.ModelID != qwen4DFlash2DraftID {
			continue
		}
		found = true
		if len(model.Specs) != 0 {
			t.Errorf("draft model %s has %d specs, want none", model.ModelID, len(model.Specs))
		}
	}
	if !found {
		t.Fatalf("draft model %s is missing from the catalog", qwen4DFlash2DraftID)
	}
}

func TestQwen4AscendDFlash2SpecPlacesTwo64GiBCards(t *testing.T) {
	_, spec := catalogSpec(t, qwen4AscendModelID, qwen4DFlash2Spec)
	for _, count := range []int{1, 4} {
		rejected, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{
			Count: count, Vendor: "ascend", MinMemoryGiB: 64,
		})
		if err != nil || rejected.Reason == "" {
			t.Errorf("%d devices were not rejected: %+v, %v", count, rejected, err)
		}
	}
	small, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{
		Count: 2, Vendor: "ascend", MinMemoryGiB: 32,
	})
	if err != nil || small.Reason == "" {
		t.Errorf("two 32 GiB devices were not rejected: %+v, %v", small, err)
	}
	accepted, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{
		Count: 2, Vendor: "ascend", MinMemoryGiB: 64,
	})
	if err != nil || accepted.Reason != "" {
		t.Fatalf("two 64 GiB devices were rejected: %+v, %v", accepted, err)
	}
	if accepted.Variables["TP_SIZE"] != int64(2) {
		t.Errorf("TP_SIZE = %v, want 2", accepted.Variables["TP_SIZE"])
	}
}

func TestQwen4AscendDFlash2SpecsUseNativeChatWeights(t *testing.T) {
	for _, name := range []string{qwen4DFlash2Spec, qwen4DFlash2Spec32} {
		t.Run(name, func(t *testing.T) {
			_, spec := catalogSpec(t, qwen4AscendModelID, name)
			for _, arg := range spec.Args {
				if arg == "--chat-template" || strings.HasPrefix(arg, "--chat-template=") {
					t.Errorf("native Qwen4 chat encoding received %q", arg)
				}
			}
			if len(spec.Weights.Sources) != 1 || len(spec.Components) != 2 {
				t.Fatal("expected one main model source and two mounted components")
			}
			primary, draft := spec.Components[0], spec.Components[1]
			mainSource := spec.Weights.Sources[0]
			if mainSource.Provider != "modelscope" || mainSource.RepoID != "Eco-Tech/Qwen4-35B-A3B-w4a8" ||
				mainSource.Revision != qwen4DFlash2MainRev || primary.MountPath != "/model" ||
				len(primary.Weights.Sources) != 1 || primary.Weights.Sources[0] != mainSource {
				t.Error("the spec and /model mount must pin the same native-chat checkpoint")
			}
			if draft.ModelID != qwen4DFlash2DraftID || draft.MountPath != qwen4DFlash2Draft ||
				len(draft.Weights.Sources) != 1 || draft.Weights.Sources[0].Provider != "modelscope" ||
				draft.Weights.Sources[0].RepoID != "RadixArk/Qwen4-35B-A3B-Dflash2" ||
				draft.Weights.Sources[0].Revision != qwen4DFlash2DraftRev {
				t.Error("the /draft mount must pin the ModelScope commit containing the DFlash2 weights")
			}
		})
	}
}

func TestQwen4AscendDFlash2SpecForTwo32GiBCards(t *testing.T) {
	_, spec := catalogSpec(t, qwen4AscendModelID, qwen4DFlash2Spec32)
	_, original := catalogSpec(t, qwen4AscendModelID, qwen4DFlash2Spec)
	if spec.Image != original.Image || len(spec.Assets) != 1 || spec.Assets[0] != original.Assets[0] {
		t.Fatal("the 32 GiB profile must use the image and runtime assets verified for these overlays")
	}
	if len(spec.PreStartArgv) != 2 || spec.PreStartArgv[1] != qwen4DFlash2Install {
		t.Fatalf("pre-start command = %v, want the DFlash2 installer", spec.PreStartArgv)
	}
	for _, pair := range [][2]string{{"--max-model-len", "131072"}, {"--max-num-seqs", "16"}, {"--tensor-parallel-size", "2"}} {
		if !containsArgumentPair(spec.Args, pair[0], pair[1]) {
			t.Errorf("missing %s %s", pair[0], pair[1])
		}
	}
	if !containsArgumentPair(spec.Args, "--speculative-config", `{"method":"dflash","model":"/draft","num_speculative_tokens":7}`) {
		t.Error("the 32 GiB profile must use DFlash2 with seven draft tokens")
	}

	for _, tt := range []struct {
		name          string
		count, nodes  int
		memoriesGiB   []float64
		wantPlacement bool
	}{
		{"two 32 GiB cards on one node", 2, 1, []float64{32, 32}, true},
		{"one card", 1, 1, []float64{32}, false},
		{"two nodes", 2, 2, []float64{32, 32}, false},
		{"undersized cards", 2, 1, []float64{31, 31}, false},
		{"mixed capacities", 2, 1, []float64{32, 64}, false},
		{"two 64 GiB cards", 2, 1, []float64{64, 64}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result, err := placement.Resolve(context.Background(), spec.Placement.Resolver, placement.GPU{
				Count: tt.count, NNodes: tt.nodes, Vendor: "ascend", MemoriesGiB: tt.memoriesGiB,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := result.Reason == ""; got != tt.wantPlacement {
				t.Fatalf("placement = %+v, want accepted = %t", result, tt.wantPlacement)
			}
			if tt.wantPlacement && (result.Variables["TP_SIZE"] != int64(2) || result.GPUMemoryMiBPerDevice > 32*1024*90/100 || result.GPUMemoryMiBPerDevice <= 0) {
				t.Errorf("placement = %+v, want TP2 within the per-card budget", result)
			}
		})
	}
}
