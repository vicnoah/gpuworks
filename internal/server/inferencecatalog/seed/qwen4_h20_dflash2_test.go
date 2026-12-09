package seed

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

const qwen4H20DFlash2Spec = "fp8-vllm-h20-3e-tp1-1m-dflash2"

func TestQwen4H20DFlash2DefaultPlacement(t *testing.T) {
	model, spec := catalogSpec(t, "qwen/qwen4-35b-a3b", qwen4H20DFlash2Spec)
	st, err := store.Open(filepath.Join(t.TempDir(), "h20.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	meta, err := json.Marshal(model.ModelConfig)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := json.Marshal([]proto.PathUsage{{Kind: "models", AvailableBytes: 2 << 40}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		mib  int64
		fits bool
	}{
		{name: "reported H20-3e capacity", mib: 143771, fits: true},
		{name: "140 GiB", mib: 140 * 1024, fits: true},
		{name: "insufficient capacity", mib: 139 * 1024, fits: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gpu := store.GPU{Index: 0, Name: "H20-3e", Vendor: "nvidia",
				ComputeCapability: "9.0", MemoryTotal: tc.mib << 20}
			node := &store.Node{UUID: "h20", GPUVendor: "nvidia", GPUs: []store.GPU{gpu}, PathUsage: string(paths)}
			materialized, err := deploy.Materialize(deploy.MaterializeInput{
				Engine: spec.Engine, TemplateArgs: spec.Args,
				Cards: []deploy.CardFacts{{Name: gpu.Name, MemoryTotalBytes: gpu.MemoryTotal}},
			})
			if err != nil {
				t.Fatal(err)
			}
			out := (planning.Input{
				Model: &store.Model{Name: model.ModelID, Meta: string(meta), WeightBytes: spec.WeightBytes},
				Node:  node, Engine: spec.Engine, Quick: materialized.Quick, GPUIndexes: []int{0},
				RuntimeWeightBytes: spec.RuntimeWeightBytes, PlacementResolver: spec.Placement.Resolver,
			}).Evaluate(st)
			if out.Result.OK != tc.fits || out.PlacementError != nil {
				t.Fatalf("%d MiB: admitted=%v, want %v, result=%+v, placement error=%v", tc.mib, out.Result.OK, tc.fits, out.Result, out.PlacementError)
			}
			if tc.fits {
				if out.Result.Plan == nil || !slices.Equal(out.Result.Plan.GPUIndexes, []int{0}) || out.Placement.Variables["TP_SIZE"] != int64(1) {
					t.Fatalf("expected a one-card plan, result=%+v, placement=%+v", out.Result, out.Placement)
				}
			} else if !slices.ContainsFunc(out.Result.Explain.Rejected, func(r scheduler.Rejected) bool {
				return r.Reason.Code == scheduler.ReasonNoFit
			}) {
				t.Fatalf("expected a capacity refusal: %+v", out.Result)
			}
		})
	}
}

func TestQwen4H20DFlash2ShippedPatch(t *testing.T) {
	_, spec := catalogSpec(t, "qwen/qwen4-35b-a3b", qwen4H20DFlash2Spec)
	if len(spec.Assets) != 1 {
		t.Fatalf("assets = %+v, want one patch archive", spec.Assets)
	}
	asset := spec.Assets[0]
	if asset.File != "assets/qwen4-vllm-dflash2.tar.gz" || asset.UnpackTo != "/opt/gpuworks/qwen4-vllm-dflash2" {
		t.Fatalf("unexpected runtime archive: %+v", asset)
	}
	assertAssetMatchesShippedFile(t, spec.Name, asset.File, asset.SHA256, asset.SizeBytes)
	entries := readCatalogArchive(t, asset.File)
	if len(entries) != 3 || len(entries["apply.py"]) == 0 {
		t.Fatalf("expected apply.py and two patches, got %d files", len(entries))
	}
	installer := string(entries["apply.py"])
	for _, file := range []struct {
		name, path, before, after string
	}{
		{"config.diff", "model_executor/models/config.py",
			"307e3633a8449cf0f401e976e3247a69504f9061be2eb7894b62b5af5e03848a",
			"568db3b2feab89b9b27b3aa29dd0742afb01959082cf1f07c15034226c1b8032"},
		{"model.diff", "models/qwen4_exp/nvidia/model.py",
			"7231086ca7f183da3806f30ffc9eb4f9e697c81e6471c206a715fcd2dd8a18cb",
			"fd15b646f527be29798ac3fcebd1f05607a39af1ae552f9222423d6d039b1e69"},
	} {
		if !strings.Contains(string(entries[file.name]), "--- a/vllm/"+file.path) {
			t.Errorf("%s does not patch %s", file.name, file.path)
		}
		for _, anchor := range []string{file.name, file.path, file.before, file.after} {
			if !strings.Contains(installer, anchor) {
				t.Errorf("installer is missing %q", anchor)
			}
		}
	}
}
