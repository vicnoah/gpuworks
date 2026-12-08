package seed

import (
	"reflect"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
)

func isStrataRunnerSpec(name string) bool {
	switch name {
	case strataRunnerSpecName, "q2-0-strata-nvidia", "iq3-xxs-strata-nvidia", "iq3-s-strata-nvidia":
		return true
	}
	return false
}

// The mount and the setup quantization share an option name in the image.
// A separate --model QUANT would replace the mount; omitting the override
// would make setup look for IQ2_XS in a different quantization's directory.
func TestStrataQuantizationsResolveMatchingWeightsAndLaunch(t *testing.T) {
	_, original := catalogSpec(t, strataModelID, strataRunnerSpecName)
	for _, tc := range []struct {
		name, quant string
		bytes       int64
	}{
		{"q2-0-strata-nvidia", "Q2_0", 66423878624},
		{"iq3-xxs-strata-nvidia", "IQ3_XXS", 75839998528},
		{"iq3-s-strata-nvidia", "IQ3_S", 83617662656},
	} {
		t.Run(tc.quant, func(t *testing.T) {
			_, spec := catalogSpec(t, strataModelID, tc.name)
			if spec.Weights.Quantization != strings.ToLower("GSQ-RCO "+tc.quant) || spec.WeightBytes != tc.bytes {
				t.Fatalf("artifact = %q / %d bytes, want %s / %d bytes", spec.Weights.Quantization, spec.WeightBytes, tc.quant, tc.bytes)
			}
			if len(spec.Weights.Sources) != 2 {
				t.Fatal("quantization needs both verified weight providers")
			}
			for i, provider := range []struct{ name, revision string }{
				{"huggingface", "ed59f92082b1e93c0e96d60a8b11aab089b52f09"},
				{"modelscope", "1868010e27505d4b8cc15970cdcc4dd76005d7de"},
			} {
				source := spec.Weights.Sources[i]
				if source.Provider != provider.name || source.RepoID != "ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF" ||
					source.Revision != provider.revision || source.Subfolder != tc.quant {
					t.Fatal("each provider must download the selected quantization's pinned subfolder")
				}
			}
			if spec.DisplayNameZHCN != "Turing 及以上 · "+tc.quant+" · Strata 0.2（并发）" ||
				spec.DisplayNameEN != "Turing+ · "+tc.quant+" · Strata 0.2 (parallel)" {
				t.Fatal("display names must identify the quantization and published image")
			}
			engine, err := deploy.SelectEngine(spec.Engine)
			if err != nil {
				t.Fatal(err)
			}
			launch, err := deploy.ResolveLaunch(deploy.ResolveLaunchInput{
				Engine: engine, Entrypoint: spec.Entrypoint, APIContract: spec.API,
				Params:             deploy.Params{ModelPath: "/model", APIPort: 30000, ServedName: "qwen38-flash-next-iq2xs-k3", TemplateArgs: spec.Args, TemplateEnv: spec.Env},
				PlacementVariables: map[string]any{"STRATA_CONTEXT": 131072, "STRATA_PARALLEL": 2},
			})
			if err != nil {
				t.Fatal(err)
			}
			// The served name reaches the adapter, which makes it an alias:
			// Strata refuses a requested name shaped like its own model IDs.
			want := []string{"--model", "/model", "--host", "0.0.0.0", "--port", "30000",
				"--served-model-name", "qwen38-flash-next-iq2xs-k3", "--family", "qwen", "--model=" + tc.quant,
				"--context", "131072", "--kv", "int8", "--vision", "yes", "--parallel", "2"}
			if !reflect.DeepEqual(launch.Argv, want) {
				t.Fatalf("launch arguments = %v, want %v", launch.Argv, want)
			}
			if !reflect.DeepEqual(launch.Entrypoint, []string{strataAdapter}) {
				t.Fatalf("launch runs %v, want the image's adapter %s", launch.Entrypoint, strataAdapter)
			}
			// Quantization changes neither device assignment nor admission, the
			// queue asset, tokenizer, API, image or its published mirrors.
			spec.Name = original.Name
			spec.DisplayNameZHCN, spec.DisplayNameEN = original.DisplayNameZHCN, original.DisplayNameEN
			spec.Weights, spec.WeightBytes, spec.Args = original.Weights, original.WeightBytes, original.Args
			spec.Placement = original.Placement
			if !reflect.DeepEqual(spec, original) {
				t.Fatal("quantization changed the shared runner launch contract")
			}
		})
	}
}
