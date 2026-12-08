package modelmetadata

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// go test ./pkg/model/modelmetadata -run 'TestRecognitionDiagnostic' -count=1
func TestRecognitionDiagnosticReasons(t *testing.T) {
	for _, tc := range []struct {
		name                string
		files               map[string]string
		check, path, detail string
	}{
		{"transformers missing identity", map[string]string{"config.json": `{}`, "model.safetensors": "weights"}, unrecognizedModelIssue, "config.json", "neither model_type nor architectures"},
		{"transformers component config", map[string]string{"config.json": `{"_class_name":"AudioVAE"}`, "model.safetensors": "weights"}, unrecognizedModelIssue, "config.json", "component"},
		{"transformers missing weights", map[string]string{"config.json": `{"model_type":"example"}`}, unrecognizedModelIssue, "config.json", "weights"},
		{"transformers missing config", map[string]string{"model.safetensors": "weights"}, unrecognizedModelIssue, "config.json", "checkpoint"},
		{"sentence empty modules", map[string]string{"modules.json": `[]`}, unrecognizedModelIssue, "modules.json", "no modules"},
		{"sentence module missing type", map[string]string{"modules.json": `[{"path":"encoder"}]`}, "metadata_unreadable", "modules.json", "type"},
		{"sentence invalid module path", map[string]string{"modules.json": `[{"path":"../outside","type":"sentence_transformers.models.Transformer"}]`}, "metadata_unreadable", "modules.json", "../outside"},
		{"modelscope missing task", map[string]string{"configuration.json": `{"model":{"type":"example"}}`}, unrecognizedModelIssue, "configuration.json", "task"},
		{"modelscope missing model", map[string]string{"configuration.json": `{"task":"text-generation"}`}, unrecognizedModelIssue, "configuration.json", "model"},
		{"modelscope missing weights", map[string]string{"configuration.json": `{"task":"text-generation","model":{"type":"example"}}`}, unrecognizedModelIssue, "configuration.json", "weights"},
		{"mistral missing params", map[string]string{"tekken.json": `{}`}, unrecognizedModelIssue, "params.json", "Mistral"},
		{"mistral empty params", map[string]string{"params.json": `{}`}, unrecognizedModelIssue, "params.json", "empty"},
		{"mistral missing tokenizer", map[string]string{"params.json": `{"dim":4}`}, unrecognizedModelIssue, "tekken.json", "does not exist"},
		{"mistral missing weights", map[string]string{"params.json": `{"dim":4}`, "tekken.json": `{}`}, unrecognizedModelIssue, ".", "consolidated*.safetensors weights"},
		{"adapter missing identity", map[string]string{"adapter_config.json": `{}`}, unrecognizedModelIssue, "adapter_config.json", "peft_type"},
		{"adapter component", map[string]string{"adapter_config.json": `{"peft_type":"LORA","base_model_name_or_path":"org/base"}`}, CheckModelComponent, "", ""},
		{"onnx missing config", map[string]string{"model.onnx": "weights"}, unrecognizedModelIssue, "config.json", "ONNX"},
		{"onnx missing identity", map[string]string{"model.onnx": "weights", "config.json": `{}`}, unrecognizedModelIssue, "config.json", "model_type"},
		{"savedmodel missing variables", map[string]string{"saved_model.pb": "graph"}, unrecognizedModelIssue, "variables/variables.index", "does not exist"},
		{"savedmodel missing graph", map[string]string{"variables/variables.index": "index"}, unrecognizedModelIssue, "saved_model.pb", "does not exist"},
		{"gguf missing identity", map[string]string{"model.gguf": gguf("", "model", 0, 0)}, "gguf_missing_architecture", "model.gguf", "general.architecture"},
		{"gguf component", map[string]string{"projector.gguf": gguf("clip", "mmproj", 0, 0)}, unrecognizedModelIssue, "projector.gguf", "component"},
		{"gguf unresolvable split", map[string]string{"model.gguf": gguf("example", "model", 0, 2)}, "unresolved_gguf_split", "model.gguf", "split"},
		{"gguf invalid split count", map[string]string{"model-00001-of-00000.gguf": gguf("example", "model", 0, 0)}, "invalid_gguf_split", "model-00001-of-00000.gguf", "split"},
		{"hub cache root", map[string]string{"blobs/a": "weights", "snapshots/revision/config.json": `{}`}, "hf_hub_cache_layout", ".", "Hugging Face blob/snapshot cache"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := Parse(context.Background(), Input{}, memory(tc.files))
			if err != nil {
				t.Fatal(err)
			}
			findings := report.Findings()
			if report.Recognized() || !slices.ContainsFunc(findings, func(f Finding) bool {
				return f.Check == tc.check && f.Path == tc.path && strings.Contains(f.Detail, tc.detail)
			}) {
				t.Fatalf("want %s at %q with detail %q: %+v", tc.check, tc.path, tc.detail, findings)
			}
		})
	}
}

func TestRecognitionDiagnosticDeduplicatesNestedJSONFailure(t *testing.T) {
	report, err := Parse(context.Background(), Input{Path: "nested"}, memory(map[string]string{"nested/config.json": "{"}))
	if err != nil {
		t.Fatal(err)
	}
	const path, cause = "nested/config.json", "unexpected end of JSON input"
	findings := report.Findings()
	var matches int
	for _, f := range findings {
		if f.Path == path || strings.Contains(f.Detail, cause) {
			if f.Path != path || f.Check != "metadata_unreadable" || f.Detail != cause {
				t.Fatalf("unexpected JSON diagnostic: %+v", f)
			}
			matches++
		}
	}
	if report.Recognized() || matches != 1 {
		t.Fatalf("expected one cause at the exact file: %+v", findings)
	}
}

func TestRecognitionDiagnosticDoesNotInventOtherFormatFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		files  map[string]string
		format string
	}{
		{"gguf needs no config", map[string]string{"model.gguf": gguf("llama", "model", 0, 0)}, "gguf"},
		{"onnx needs no checkpoint", map[string]string{"config.json": `{"model_type":"example"}`, "model.onnx": "weights"}, "onnx"},
		{"mistral needs no transformers config", map[string]string{"params.json": `{"dim":4}`, "tekken.json": `{}`, "consolidated.safetensors": "weights"}, "mistral"},
		{"modelscope needs no transformers config", map[string]string{"configuration.json": `{"task":"text-generation","model":{"type":"example"}}`, "pytorch_model.pt": "weights"}, "modelscope"},
		{"auxiliary modelscope declaration", map[string]string{"config.json": `{"model_type":"example"}`, "configuration.json": `{"task":"text-generation"}`, "custom.safetensors": "weights"}, "transformers"},
		{"savedmodel needs no config", map[string]string{"saved_model.pb": "graph", "variables/variables.index": "index"}, "savedmodel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Parse(context.Background(), Input{}, memory(tc.files))
			if err != nil {
				t.Fatal(err)
			}
			if !r.Recognized() {
				t.Fatalf("valid %s rejected: %+v", tc.format, r.Findings())
			}
			if len(r.Entries) != 1 || r.Entries[0].Format != tc.format {
				t.Fatalf("entry changed: %+v", r)
			}
			for _, f := range r.Findings() {
				if f.Check != "unknown_task" {
					t.Errorf("unrelated format diagnostic on a valid model: %+v", f)
				}
			}
		})
	}
}

func TestRecognitionDiagnosticEmptyReportDoesNotGuess(t *testing.T) {
	report := Report{}
	if report.Recognized() || !slices.Equal(report.Findings(), []Finding{{Check: CheckNoModelEntry}}) {
		t.Fatalf("empty report findings = %+v", report.Findings())
	}
}
