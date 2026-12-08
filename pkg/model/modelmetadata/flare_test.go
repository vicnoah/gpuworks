package modelmetadata

import (
	"context"
	"slices"
	"testing"
)

// The root of local-inference-lab/DeepSeek-V4.1-Flash-1017-FLARE at
// 92cba9e4fc8a6ff24e53913606fce28600eab632 (branch gb202), with one file of
// each per-rank companion kind: one model, served by Flare.
func TestFlareRuntimeCoreIsOneModel(t *testing.T) {
	files := memory(map[string]string{
		".gitattributes":    "*.safetensors filter=lfs",
		"LICENSE":           "MIT",
		"README.md":         "# DeepSeek V4.1 Flash 1017 on four RTX PRO 6000 Blackwell GPUs\n",
		"model.safetensors": "primary",
		"publisher.json":    `[{"namespace":"local-inference-lab"}]`,
		"deployments/gb202-tp4/engram-0-shard-0-weights.safetensors": "engram",
		"deployments/gb202-tp4/rank-0/graphs.safetensors":            "graphs",
		"weights/tp4/rank-0/layer-000.safetensors":                   "layer",
		"weights/tp4/rank-0/misc.safetensors":                        "misc",
	})
	r, err := Parse(context.Background(), Input{Path: "."}, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Entries) != 1 {
		t.Fatalf("entries = %+v, want exactly one", r.Entries)
	}
	e := r.Entries[0]
	if e.Format != "flare" || e.Path != "." || e.Incomplete || len(e.Missing) != 0 {
		t.Fatalf("entry = %+v", e)
	}
	if want := []string{"model.safetensors", "publisher.json"}; !slices.Equal(e.Files, want) {
		t.Fatalf("files = %v, want %v", e.Files, want)
	}
	for _, issue := range r.Issues {
		if issue.Code == unrecognizedModelIssue {
			t.Errorf("recognized directory still reports %+v", issue)
		}
	}
}

// A model.safetensors without the publisher profile and the per-rank
// companions is not a Flare core; the rule leaves the directory to the others.
func TestFlareRuleNeedsTheCoreLayout(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no publisher":   {"model.safetensors": "x", "deployments/a/b.safetensors": "y"},
		"no deployments": {"model.safetensors": "x", "publisher.json": "[]"},
		"no primary":     {"publisher.json": "[]", "deployments/a/b.safetensors": "y"},
	} {
		r, err := Parse(context.Background(), Input{Path: "."}, memory(files))
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(r.Entries, func(e Entry) bool { return e.Format == "flare" }) {
			t.Errorf("%s: entries = %+v, want no flare entry", name, r.Entries)
		}
	}
}
