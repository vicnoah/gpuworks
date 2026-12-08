package seed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/pkg/catalogasset"
)

// The Ascend 910B recipes for Qwen4-35B-A3B run the Eco-Tech W4A8 checkpoint,
// whose repository ships no chat template at all: without one the engine answers
// /health and still rejects every /v1/chat/completions request with 400. The
// recipes therefore deliver the official Qwen4 template as an asset and pass
// --chat-template explicitly. It travels as one archive unpacked to a directory,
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
	if !slices.Contains(spec.Args, "--chat-template") || !slices.Contains(spec.Args, qwen4AscendChatPath) {
		t.Errorf("spec %s args=%v, want --chat-template %s", spec.Name, spec.Args, qwen4AscendChatPath)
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
