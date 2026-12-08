package modelmetadata

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func findingOf(findings []Finding, check string) (Finding, bool) {
	i := slices.IndexFunc(findings, func(f Finding) bool { return f.Check == check })
	if i < 0 {
		return Finding{}, false
	}
	return findings[i], true
}

func qwenImageFiles(over map[string]string) map[string]string {
	files := map[string]string{
		"model_index.json":                                `{"_class_name":"QwenImagePipeline","scheduler":["diffusers","FlowMatchEulerDiscreteScheduler"],"transformer":["diffusers","QwenImageTransformer2DModel"],"vae":["diffusers","AutoencoderKLQwenImage"],"processor":["transformers","Qwen3VLProcessor"],"text_encoder":["transformers","Qwen3VLForConditionalGeneration"]}`,
		"scheduler/scheduler_config.json":                 `{"_class_name":"FlowMatchEulerDiscreteScheduler"}`,
		"transformer/config.json":                         `{"_class_name":"QwenImageTransformer2DModel"}`,
		"transformer/diffusion_pytorch_model.safetensors": "weights",
		"vae/config.json":                                 `{"_class_name":"AutoencoderKLQwenImage"}`,
		"vae/diffusion_pytorch_model.safetensors":         "weights",
		"processor/preprocessor_config.json":              `{}`,
		"text_encoder/config.json":                        `{"model_type":"qwen3_vl"}`,
		"text_encoder/model-00001-of-00002.safetensors":   "weights",
		"text_encoder/model-00002-of-00002.safetensors":   "weights",
		"text_encoder/model.safetensors.index.json":       `{"weight_map":{"a":"model-00001-of-00002.safetensors","b":"model-00002-of-00002.safetensors"}}`,
	}
	for name, body := range over {
		if body == "" {
			delete(files, name)
		} else {
			files[name] = body
		}
	}
	return files
}

func parsedFindings(t *testing.T, files map[string]string) (Report, []Finding) {
	t.Helper()
	r, err := Parse(context.Background(), Input{Path: "."}, memory(files))
	if err != nil {
		t.Fatal(err)
	}
	return r, r.Findings()
}

// The GWKS-199 case: GPUWorks has no contract for two component classes the
// pipeline really uses. The model is sound; only the unverified components
// are reported, nothing missing.
func TestComponentWithoutContractIsReportedUnverified(t *testing.T) {
	r, findings := parsedFindings(t, qwenImageFiles(nil))
	if r.Recognized() {
		t.Fatalf("an unverified component was recognized as complete: %+v", r)
	}
	for _, f := range findings {
		if f.Check != "unverified_component" && f.Check != "unknown_task" {
			t.Errorf("a sound model has a %s finding: %+v", f.Check, f)
		}
	}
	if _, ok := findingOf(findings, "unverified_component"); !ok {
		t.Fatalf("findings=%+v", findings)
	}
}

func TestMissingFilesNameWhoRequiresThem(t *testing.T) {
	for _, c := range []struct {
		name   string
		remove string
		check  string
		path   string
	}{
		// The pipeline's manifest names the component directory.
		{"component directory", "vae/config.json,vae/diffusion_pytorch_model.safetensors", CheckDeclaredFileMissing, "vae"},
		// Only GPUWorks' contract for an AutoencoderKL asks for config.json.
		{"contract config", "vae/config.json", CheckContractFileMissing, "vae/config.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			over := map[string]string{}
			for _, name := range strings.Split(c.remove, ",") {
				over[name] = ""
			}
			_, findings := parsedFindings(t, qwenImageFiles(over))
			missing := slices.IndexFunc(findings, func(f Finding) bool {
				return f.Path == c.path && (f.Check == CheckDeclaredFileMissing || f.Check == CheckContractFileMissing)
			})
			if missing < 0 || findings[missing].Check != c.check {
				t.Fatalf("want %s at %s: %+v", c.check, c.path, findings)
			}
		})
	}
}

// A shard the model's own index lists is missing: the model says so, not a
// GPUWorks contract.
func TestShardTheIndexListsIsDeclaredMissing(t *testing.T) {
	r, findings := parsedFindings(t, map[string]string{
		"config.json":                      `{"model_type":"qwen3"}`,
		"model-00001-of-00002.safetensors": "weights",
		"model.safetensors.index.json":     `{"weight_map":{"a":"model-00001-of-00002.safetensors","b":"model-00002-of-00002.safetensors"}}`,
	})
	missing, ok := findingOf(findings, CheckDeclaredFileMissing)
	if r.Recognized() || !ok || missing.Path != "model-00002-of-00002.safetensors" {
		t.Fatalf("findings=%+v", findings)
	}
}

func TestEntryFindings(t *testing.T) {
	for _, c := range []struct {
		name   string
		report Report
		check  string
	}{
		{"nothing recognized", Report{}, CheckNoModelEntry},
		{"component of a model", Report{Component: true}, CheckModelComponent},
		{"two entries", Report{Entries: []Entry{{Path: "a", Format: "gguf"}, {Path: "b", Format: "gguf"}}}, CheckMultipleModelEntries},
		// Incomplete with nothing to say why still says so.
		{"unexplained", Report{Entries: []Entry{{Path: ".", Incomplete: true}}, Issues: []Issue{{Path: ".", Code: "unknown_task"}}}, CheckIncompleteEntry},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.report.Recognized() {
				t.Fatal("recognized")
			}
			if _, ok := findingOf(c.report.Findings(), c.check); !ok {
				t.Fatalf("want %s: %+v", c.check, c.report.Findings())
			}
		})
	}
	complete := Report{Entries: []Entry{{Path: ".", Format: "transformers"}}, Issues: []Issue{{Path: ".", Code: "unknown_task"}}}
	if !complete.Recognized() {
		t.Fatal("one complete entry not recognized")
	}
	if findings := complete.Findings(); len(findings) != 1 || findings[0].Check != "unknown_task" {
		t.Fatalf("a complete entry's note: %+v", findings)
	}
}

// Ordinary registration needs one complete entry and whole bytes.
func TestDirInspectionComplete(t *testing.T) {
	complete := Report{Entries: []Entry{{Path: "."}}}
	for _, c := range []struct {
		name string
		in   DirInspection
		want bool
	}{
		{"complete", DirInspection{Report: complete}, true},
		{"unfinished download", DirInspection{Report: complete, Findings: []Finding{{Check: CheckUnfinishedDownload, Path: "a.part"}}}, false},
		{"empty", DirInspection{Report: complete, Findings: []Finding{{Check: CheckEmptyModelDir}}}, false},
		{"not recognized", DirInspection{Report: Report{}}, false},
	} {
		if got := c.in.Complete(); got != c.want {
			t.Errorf("%s: complete=%v", c.name, got)
		}
	}
}
