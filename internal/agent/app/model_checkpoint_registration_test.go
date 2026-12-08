package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/modelscan"
	"gpuworks.ai/gpuworks/pkg/model/modelmetadata"
)

func TestInspectQuantizedCheckpointAndScan(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "Qwen3.8-27B-w8a8")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"config.json":        `{"architectures":["Qwen3_5ForConditionalGeneration"],"model_type":"qwen3_5"}`,
		"configuration.json": `{"task":"image-text-to-text"}`,
	}
	weightMap := map[string]string{}
	for i := 1; i <= 10; i++ {
		name := fmt.Sprintf("quant_model_weights-%05d-of-00010.safetensors", i)
		weightMap[fmt.Sprintf("tensor.%d", i)] = name
		files[name] = "fixture weights; no tensor loading in registration"
	}
	index, err := json.Marshal(map[string]any{"weight_map": weightMap})
	if err != nil {
		t.Fatal(err)
	}
	files["quant_model_weights.safetensors.index.json"] = string(index)
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got := inspectModelDirRPC(t, dir)
	if !got.Report.Recognized() || len(got.Report.Entries[0].Files) != 10 || got.SizeBytes <= 0 {
		t.Fatalf("inspection=%+v", got)
	}
	entry := got.Report.Entries[0]
	if entry.Format != "transformers" || entry.Incomplete || len(entry.Tasks) != 1 || entry.Tasks[0] != "image-text-to-text" {
		t.Fatalf("entry=%+v", entry)
	}
	scan, err := modelscan.Scan(context.Background(), root, modelscan.Options{})
	if err != nil || len(scan.Candidates) != 1 || scan.Candidates[0].Incomplete {
		t.Fatalf("scan=%+v err=%v", scan, err)
	}
	missing := "quant_model_weights-00010-of-00010.safetensors"
	if err := os.Remove(filepath.Join(dir, missing)); err != nil {
		t.Fatal(err)
	}
	got = inspectModelDirRPC(t, dir)
	if got.Report.Recognized() || !slices.Contains(got.Findings, modelmetadata.Finding{Check: modelmetadata.CheckDeclaredFileMissing, Path: missing}) {
		t.Fatalf("missing shard inspection=%+v", got)
	}
}

func TestInspectCheckpointKeepsMetadataFailure(t *testing.T) {
	for _, tc := range []struct{ name, index, body string }{
		{"standard", "model.safetensors.index.json", `{"weight_map":`},
		{"custom", "quant_model_weights.safetensors.index.json", `{"weight_map":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range map[string]string{"config.json": `{"model_type":"example"}`, tc.index: tc.body} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
					t.Fatal(err)
				}
			}
			got := inspectModelDirRPC(t, dir)
			if got.Report.Recognized() || !slices.ContainsFunc(got.Findings, func(f modelmetadata.Finding) bool {
				return f.Check == "metadata_unreadable" && f.Path == tc.index && strings.Contains(f.Detail, "EOF")
			}) || strings.Contains(modelmetadata.FindingsText(got.Findings), "rather than its parent") {
				t.Fatalf("parse failure hidden: %+v", got.Findings)
			}
		})
	}
}
