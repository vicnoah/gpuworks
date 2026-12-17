package seed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/pkg/catalogasset"
)

// The Ascend 910B MTP recipe for Qwen4-35B-A3B pins the older Eco-Tech W4A8 checkpoint,
// whose repository ships no chat template at all: without one the engine answers
// /health and still rejects every /v1/chat/completions request with 400. The
// recipe therefore delivers the official Qwen4 template as an asset. The
// launcher passes --chat-template only when the mounted weights use the older
// architecture. The template travels as an archive unpacked to a directory,
// because a single-file mount is not reliable on udocker nodes; the
// file inside carries a .txt suffix because that is what pkg/catalogasset
// accepts, and vLLM reads --chat-template by opening the path, whatever it is
// called. The digest below is the official template's own, so a reformat of the
// shipped file fails here instead of at asset install time on a node.
const (
	qwen4AscendModelDir  = "catalog/models/qwen/qwen4-35b-a3b"
	qwen4AscendModelID   = "qwen/qwen4-35b-a3b"
	qwen4AscendSpecName  = "w4a8-vllm-ascend-910b-tp2"
	qwen4AscendChatAsset = "assets/qwen4-35b-a3b-chat-template.tar.gz"
	qwen4AscendChatDir   = "/opt/gpuworks/qwen4-35b-a3b"
	qwen4AscendChatEntry = "chat_template.txt"
	qwen4AscendChatPath  = qwen4AscendChatDir + "/" + qwen4AscendChatEntry
	qwen4AscendChatSHA   = "fa5c7fb06ab489f810663114f507c0473460162d89721c3b6b85081a1b65da4f"
	qwen4AscendChatBytes = 11670
)

// readCatalogArchive returns the regular files of one shipped asset archive, and
// proves on the way that the agent would accept it.
func readCatalogArchive(t *testing.T, assetFile string) map[string][]byte {
	t.Helper()
	raw, err := fs.ReadFile(embeddedCatalog, qwen4AscendModelDir+"/"+assetFile)
	if err != nil {
		t.Fatalf("embedded asset %s: %v", assetFile, err)
	}
	if _, err := catalogasset.ValidateTarGzip(bytes.NewReader(raw)); err != nil {
		t.Fatalf("asset %s is not an archive the agent accepts: %v", assetFile, err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("open %s: %v", assetFile, err)
	}
	defer gz.Close()
	entries := map[string][]byte{}
	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read %s: %v", assetFile, err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read %s entry %s: %v", assetFile, header.Name, err)
		}
		entries[header.Name] = body
	}
	return entries
}

// assertAssetMatchesShippedFile checks the digest and size a spec declares
// against the archive the catalog actually embeds.
func assertAssetMatchesShippedFile(t *testing.T, specName, assetFile, declaredSHA string, declaredSize int64) {
	t.Helper()
	raw, err := fs.ReadFile(embeddedCatalog, qwen4AscendModelDir+"/"+assetFile)
	if err != nil {
		t.Fatalf("embedded asset %s: %v", assetFile, err)
	}
	if digest := fmt.Sprintf("%x", sha256.Sum256(raw)); digest != declaredSHA {
		t.Errorf("spec %s declares sha256 %s for %s but the shipped archive hashes to %s", specName, declaredSHA, assetFile, digest)
	}
	if int64(len(raw)) != declaredSize {
		t.Errorf("spec %s declares size_bytes %d for %s but the shipped archive is %d bytes", specName, declaredSize, assetFile, len(raw))
	}
}

func TestQwen4AscendSpecShipsTheOfficialChatTemplate(t *testing.T) {
	_, spec := catalogSpec(t, qwen4AscendModelID, qwen4AscendSpecName)
	if len(spec.Assets) != 1 {
		t.Fatalf("spec %s assets=%+v, want exactly the chat template", spec.Name, spec.Assets)
	}
	asset := spec.Assets[0]
	if asset.File != qwen4AscendChatAsset || asset.UnpackTo != qwen4AscendChatDir {
		t.Errorf("spec %s asset=%+v, want %s unpacked to %s", spec.Name, asset, qwen4AscendChatAsset, qwen4AscendChatDir)
	}
	assertAssetMatchesShippedFile(t, spec.Name, asset.File, asset.SHA256, asset.SizeBytes)

	entries := readCatalogArchive(t, asset.File)
	template, ok := entries[qwen4AscendChatEntry]
	if !ok || len(entries) != 1 {
		t.Fatalf("archive %s holds %d files, want only %s", asset.File, len(entries), qwen4AscendChatEntry)
	}
	if digest := fmt.Sprintf("%x", sha256.Sum256(template)); digest != qwen4AscendChatSHA {
		t.Errorf("shipped chat template hashes to %s, want the official %s", digest, qwen4AscendChatSHA)
	}
	if len(template) != qwen4AscendChatBytes {
		t.Errorf("shipped chat template is %d bytes, want %d", len(template), qwen4AscendChatBytes)
	}
}

func TestQwen4AscendLaunchUsesMountedModelChatEncoding(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("GPUWORKS_TEST_STRICT") == "1" {
			t.Fatal(err)
		}
		t.Skip("python3 is required to run the catalog launcher")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "vllm"), []byte("#!/bin/sh\nprintf '%s\\000' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// The mounted config of f754bbe1 names Qwen4Exp. The configs of 7c3c16e
	// and 38624b4d both name Qwen4Moe, which enables the image's native renderer.
	const legacyConfig = `{"architectures":["Qwen4ExpForConditionalGeneration"]}`
	const nativeConfig = `{"architectures":["Qwen4MoeForConditionalGeneration"]}`
	for _, tc := range []struct {
		name       string
		configJSON string
		cmd        []string
		extra      []string
		chatArgs   []string
	}{
		{"legacy", legacyConfig, nil, nil, []string{"--chat-template", qwen4AscendChatPath}},
		{"native", nativeConfig, nil, nil, nil},
		{"legacy-cmd-override", legacyConfig, []string{"--port", "30000"}, nil, []string{"--chat-template", qwen4AscendChatPath}},
		{"native-cmd-override", nativeConfig, []string{"--port", "30000"}, nil, nil},
		{"legacy-custom-template-in-cmd", legacyConfig, []string{"--port", "30000", "--chat-template", "/custom template.jinja"}, nil, nil},
		{"legacy-custom-template-equals", legacyConfig, nil, []string{"--chat-template=/custom template.jinja"}, nil},
		{"legacy-custom-template-underscore", legacyConfig, nil, []string{"--chat_template", "/custom template.jinja"}, nil},
		{"legacy-custom-template-underscore-equals", legacyConfig, nil, []string{"--chat_template=/custom template.jinja"}, nil},
		{"config-without-architectures", "{}", nil, nil, nil},
		{"missing-config", "", nil, nil, nil},
	} {
		for _, specName := range []string{qwen4AscendSpecName, qwen4DFlash2Spec, qwen4DFlash2Spec32} {
			t.Run(tc.name+"/"+specName, func(t *testing.T) {
				_, spec := catalogSpec(t, qwen4AscendModelID, specName)
				model := filepath.Join(t.TempDir(), "mounted model")
				if err := os.Mkdir(model, 0o700); err != nil {
					t.Fatal(err)
				}
				if tc.configJSON != "" {
					if err := os.WriteFile(filepath.Join(model, "config.json"), []byte(tc.configJSON), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				engine, err := deploy.SelectEngine(spec.Engine)
				if err != nil {
					t.Fatal(err)
				}
				launch, err := deploy.ResolveLaunch(deploy.ResolveLaunchInput{
					Engine: engine,
					Params: deploy.Params{
						ModelPath: model, APIPort: 30000, AssignedGPUs: 2,
						TensorParallel: 2, TemplateArgs: spec.Args, TemplateEnv: spec.Env, ExtraArgs: tc.extra,
					},
					ComponentModelMount: model,
					Entrypoint:          spec.Entrypoint,
					ContainerOverrides:  deploy.ContainerOverrides{CmdDisplay: deploy.FormatArgsText(tc.cmd)},
				})
				if err != nil {
					t.Fatal(err)
				}
				if len(launch.Entrypoint) != 4 || launch.Entrypoint[0] != "python3" || launch.Entrypoint[3] != model {
					t.Fatal("launcher must receive the model mount even when Cmd replaces the generated argv")
				}
				cmd := exec.CommandContext(t.Context(), python, append(launch.Entrypoint[1:], launch.Argv...)...)
				out, err := cmd.CombinedOutput()
				if tc.configJSON == "" {
					if err == nil || !bytes.Contains(out, []byte("FileNotFoundError")) || !bytes.Contains(out, []byte("config.json")) {
						t.Fatalf("launcher should fail on missing config.json, got %v and %q", err, out)
					}
					return
				}
				if err != nil {
					t.Fatalf("run launcher: %v: %s", err, out)
				}
				words := bytes.Split(bytes.TrimSuffix(out, []byte{0}), []byte{0})
				got := make([]string, 0, len(words))
				for _, word := range words {
					got = append(got, string(word))
				}
				engineArgs := tc.cmd
				if engineArgs == nil {
					if len(launch.Argv) == 0 || launch.Argv[0] != model || slices.Contains(launch.Argv, "--chat-template") {
						t.Fatal("default engine argv must contain the model and leave chat template selection to the launcher")
					}
					engineArgs = launch.Argv[1:]
					if len(engineArgs) < len(tc.extra) || !slices.Equal(engineArgs[len(engineArgs)-len(tc.extra):], tc.extra) {
						t.Fatal("user arguments must reach the launcher")
					}
				}
				want := append([]string{"serve", model}, engineArgs...)
				want = append(want, tc.chatArgs...)
				if !slices.Equal(got, want) {
					t.Errorf("vLLM argv = %q, want %q", got, want)
				}
			})
		}
	}
}
