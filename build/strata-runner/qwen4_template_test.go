package strata_test

import (
	"os"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/inferencecatalog"
	"gpuworks.ai/gpuworks/internal/server/placement"
)

func qwen4CompactSpec(t *testing.T) inferencecatalog.InferenceSpec {
	t.Helper()
	raw, err := os.ReadFile("../inference-templates/qwen4-strata/compact.yaml")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := inferencecatalog.ParseYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Models) != 1 || len(catalog.Models[0].Specs) != 1 {
		t.Fatal("expected one importable Compact spec")
	}
	return catalog.Models[0].Specs[0]
}

func TestQwen4CompactContract(t *testing.T) {
	spec := qwen4CompactSpec(t)
	engine, err := deploy.SelectEngine(spec.Engine)
	if err != nil {
		t.Fatal(err)
	}
	for driver, want := range map[string]string{proto.RuntimeDriverKube: "0.0.0.0", proto.RuntimeDriverHost: "127.0.0.1"} {
		t.Run(driver, func(t *testing.T) {
			launch, err := deploy.ResolveLaunch(deploy.ResolveLaunchInput{
				Engine: engine, Entrypoint: spec.Entrypoint,
				Params: deploy.Params{
					TemplateArgs: spec.Args, Host: deploy.RuntimeBindHost(driver),
					ModelPath: "/model", ServedName: "compact", APIPort: 30001, AssignedGPUs: 1, TensorParallel: 1,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.Index(launch.Argv, "--host")
			if i < 0 || i+1 >= len(launch.Argv) || launch.Argv[i+1] != want {
				t.Errorf("argv %q should bind to %s", launch.Argv, want)
			}
		})
	}
	if spec.API == nil {
		t.Fatal("missing API contract")
	}
	if got := spec.API.TokenizerRef; got != "hf://Qwen/Qwen4-35B-A3B@c06f0c19d9411aba77f8d5948f69ae825c7161cb" {
		t.Errorf("evaluation tokenizer = %q", got)
	}
	for field, want := range map[string]string{"timings.prompt_ms": "prefill_seconds", "timings.predicted_ms": "decode_seconds"} {
		if got := spec.API.RequestStats[field]; got.To != want || got.Scale != 0.001 {
			t.Errorf("%s mapping = %+v, want %s scaled by 0.001", field, got, want)
		}
	}
}

func TestQwen4CompactPlacement(t *testing.T) {
	spec := qwen4CompactSpec(t)
	if spec.Placement == nil {
		t.Fatal("missing Qwen4 placement resolver")
	}
	for _, tc := range []struct {
		name   string
		nodes  int
		cards  int
		gib    float64
		accept bool
	}{
		{"20 GiB card", 1, 1, 20, true},
		{"smaller card", 1, 1, 16, false},
		{"two local cards", 1, 2, 20, false},
		{"two single-card nodes", 2, 1, 20, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := placement.Resolve(t.Context(), spec.Placement.Resolver, placement.GPU{
				Vendor: "nvidia", Count: tc.cards, NNodes: tc.nodes, MinMemoryGiB: tc.gib,
			})
			if err != nil {
				t.Fatal(err)
			}
			if (result.Reason == "") != tc.accept || (tc.accept && result.GPUMemoryMiBPerDevice != 18000) {
				t.Fatalf("placement = %+v", result)
			}
		})
	}
}
