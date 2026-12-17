package modelmetadata

import (
	"context"
	"slices"
	"testing"
)

func parseOne(t *testing.T, files map[string]string) Entry {
	t.Helper()
	r, err := Parse(context.Background(), Input{Path: "."}, memory(files))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Entries) != 1 {
		t.Fatalf("entries = %+v, want exactly one", r.Entries)
	}
	for _, issue := range r.Issues {
		if issue.Code == unrecognizedModelIssue {
			t.Errorf("recognized directory still reports %+v", issue)
		}
	}
	return r.Entries[0]
}

// The whole of chenwainuo/Qwen4-35B-A3B-qwen4_fast at 19470ce0 (assets and
// most shards left out): three pack folders and the tokenizer. One model,
// served by qwen4_fast.
func TestQwen4FastRepositoryIsOneModel(t *testing.T) {
	e := parseOne(t, map[string]string{
		".gitattributes":                                 "*.q4b filter=lfs",
		"README.md":                                      "# qwen4_fast\n",
		"assets/chart_engine_comparison.png":             "png",
		"iq3_xxs/Qwen4-35B-A3B-ngram-IQ4_NL.gguf":        "GGUF",
		"iq3_xxs/dflash2_q4.q4iq":                        "pack",
		"iq3_xxs/qwen4_iq.q4iq":                          "pack",
		"nvfp4/dflash2.q4b":                              "pack",
		"nvfp4/qwen4_gpu.q4b":                            "pack",
		"nvfp4/ple_fp8/model-00001-of-00011.safetensors": "fp8",
		"tokenizer-compat/tokenizer.json":                "{}",
		"ud_iq4_xs/qwen4_ud_iq4xs.q4iq":                  "pack",
	})
	if e.Format != "qwen4_fast" || e.Path != "." || e.Incomplete || len(e.Missing) != 0 {
		t.Fatalf("entry = %+v", e)
	}
	want := []string{"iq3_xxs/dflash2_q4.q4iq", "iq3_xxs/qwen4_iq.q4iq", "nvfp4/dflash2.q4b", "nvfp4/qwen4_gpu.q4b", "ud_iq4_xs/qwen4_ud_iq4xs.q4iq"}
	if !slices.Equal(e.Files, want) {
		t.Fatalf("files = %v, want %v", e.Files, want)
	}
}

// A template that mounts only nvfp4/ downloads it under its repository path;
// a copy of the folder's contents has the packs at the top.
func TestQwen4FastSingleFolderIsOneModel(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"under its path": {"nvfp4/qwen4_gpu.q4b": "pack", "nvfp4/dflash2.q4b": "pack", "nvfp4/ple_fp8/model-00005-of-00011.safetensors": "fp8"},
		"flattened":      {"qwen4_gpu.q4b": "pack", "dflash2.q4b": "pack", "ple_fp8/model-00005-of-00011.safetensors": "fp8"},
	} {
		t.Run(name, func(t *testing.T) {
			if e := parseOne(t, files); e.Format != "qwen4_fast" || len(e.Files) != 2 {
				t.Fatalf("entry = %+v", e)
			}
		})
	}
}

// A directory without a pack is left to the other rules.
func TestQwen4FastRuleNeedsAPack(t *testing.T) {
	r, err := Parse(context.Background(), Input{Path: "."}, memory(map[string]string{
		"README.md": "# qwen4_fast", "nvfp4/qwen4_gpu.q4b.incomplete": "partial", "tokenizer-compat/tokenizer.json": "{}",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(r.Entries, func(e Entry) bool { return e.Format == "qwen4_fast" }) {
		t.Fatalf("entries = %+v, want no qwen4_fast entry", r.Entries)
	}
}
