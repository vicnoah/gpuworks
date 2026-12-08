package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/pkg/model/modelmetadata"
)

// Directories as the download tools leave them on a node. The server admits a
// directory from the agent's inspection and derives the model ID from the
// path it answers with (GWKS-823), so the agent must find each layout a
// complete model, with its size the bytes behind the links, and answer with
// the path it was given, not one with its links resolved.
//
// go test ./internal/agent/app -run '^TestInspectDirFindsCompleteModelsInTheLayoutsDownloadToolsLeave$'
func TestInspectDirFindsCompleteModelsInTheLayoutsDownloadToolsLeave(t *testing.T) {
	const config = `{"architectures":["Qwen3ForCausalLM"],"model_type":"qwen3","torch_dtype":"bfloat16"}`
	const weights = "safetensors weights"
	root := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}

	// huggingface_hub's cache: the repository folder holds content-addressed
	// blobs, refs/main naming the commit, and one folder per commit under
	// snapshots whose files are relative links into ../../blobs.
	const commit = "c1899de289a04d12100db370d81485cdf75e47ca"
	repo := filepath.Join(root, "huggingface", "hub", "models--Qwen--Qwen3-0.6B")
	write(filepath.Join(repo, "refs", "main"), commit)
	write(filepath.Join(repo, "blobs", "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"), config)
	write(filepath.Join(repo, "blobs", "f0e1d2c3b4a5968778695a4b3c2d1e0f0123456789abcdef0123456789abcdef"), weights)
	snapshot := filepath.Join(repo, "snapshots", commit)
	link("../../blobs/a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", filepath.Join(snapshot, "config.json"))
	link("../../blobs/f0e1d2c3b4a5968778695a4b3c2d1e0f0123456789abcdef0123456789abcdef", filepath.Join(snapshot, "model.safetensors"))

	// ModelScope's cache: <org>/<name> with "." in the name written "___",
	// and the tool's own metadata files beside the model.
	modelScope := filepath.Join(root, "modelscope", "hub", "models", "Qwen", "Qwen3-0___6B")
	write(filepath.Join(modelScope, "config.json"), config)
	write(filepath.Join(modelScope, "model.safetensors"), weights)
	const configuration, version = `{"framework":"pytorch","task":"text-generation"}`, "Revision:master,CreatedAt:1756691498"
	write(filepath.Join(modelScope, "configuration.json"), configuration)
	write(filepath.Join(modelScope, ".mv"), version)
	write(filepath.Join(modelScope, ".msc"), "")

	for _, tc := range []struct {
		name, path string
		wantSize   int64
	}{
		// The size is the bytes behind the links, not the links themselves.
		{name: "a Hugging Face cache snapshot", path: snapshot, wantSize: int64(len(config) + len(weights))},
		{name: "a ModelScope cache", path: modelScope + "/", wantSize: int64(len(config) + len(weights) + len(configuration) + len(version))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &NodeRuntime{}
			result, err := n.OnRPC(context.Background(), proto.RPCModelInspectDir, mustRaw(t, map[string]any{"path": tc.path}))
			if err != nil {
				t.Fatalf("inspect %s: %v", tc.path, err)
			}
			got := result.(modelmetadata.DirInspection)
			if !got.Complete() || len(got.Findings) != 0 {
				t.Fatalf("inspection of %s is not a complete model: recognized=%v findings=%+v", tc.path, got.Report.Recognized(), got.Findings)
			}
			if got.Path != filepath.Clean(tc.path) {
				t.Fatalf("path = %q, want %q as given", got.Path, filepath.Clean(tc.path))
			}
			if got.SizeBytes != tc.wantSize {
				t.Fatalf("size = %d, want %d", got.SizeBytes, tc.wantSize)
			}
			if got.Report.ConfigRaw != config {
				t.Fatalf("config = %q, want config.json read through the link", got.Report.ConfigRaw)
			}
		})
	}
}
