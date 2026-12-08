package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/pkg/model/modelmetadata"
)

func TestInspectModelDirPreservesRecognitionReasons(t *testing.T) {
	for _, tc := range []struct{ name, config, check, cause string }{
		{"identity", `{}`, "unrecognized_model", "neither model_type nor architectures"},
		{"weights", `{"model_type":"example"}`, "unrecognized_model", "no supported checkpoint weights"},
		{"json", `{`, "metadata_unreadable", "unexpected end of JSON input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(tc.config), 0644); err != nil {
				t.Fatal(err)
			}
			got := inspectModelDirRPC(t, dir)
			if got.Report.Recognized() || !slices.ContainsFunc(got.Findings, func(f modelmetadata.Finding) bool {
				return f.Check == tc.check && f.Path == "config.json" && strings.Contains(f.Detail, tc.cause)
			}) {
				t.Fatalf("recognition reason lost: %+v", got)
			}
			if strings.Count(modelmetadata.FindingsText(got.Findings), tc.cause) != 1 {
				t.Fatalf("repeated cause: %+v", got.Findings)
			}
		})
	}
}

func TestInspectModelDirPreservesAssetFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		check string
		paths []string
	}{
		{"empty weight", map[string]string{"config.json": `{"model_type":"example"}`, "model.safetensors": ""}, "metadata_unreadable", []string{"model.safetensors"}},
		{"empty ONNX", map[string]string{"config.json": `{"model_type":"example"}`, "model.onnx": ""}, "unrecognized_model", []string{"model.onnx"}},
		{"empty SavedModel", map[string]string{"saved_model.pb": "", "variables/variables.index": ""}, "unrecognized_model", []string{"saved_model.pb", "variables/variables.index"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range tc.files {
				filename := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filename, []byte(body), 0644); err != nil {
					t.Fatal(err)
				}
			}
			got := inspectModelDirRPC(t, dir)
			if got.Report.Recognized() {
				t.Fatalf("recognized invalid model assets: %+v", got.Report)
			}
			for _, path := range tc.paths {
				if !slices.ContainsFunc(got.Findings, func(f modelmetadata.Finding) bool {
					return f.Check == tc.check && f.Path == path && f.Detail == "file is empty"
				}) {
					t.Errorf("missing empty-file finding for %q: %+v", path, got.Findings)
				}
			}
		})
	}
}
