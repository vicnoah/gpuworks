package modelmetadata

import (
	"context"
	"slices"
	"testing"
)

// The root of jesdga/Qwen4-35B-A3B-Basalt at
// 6c7102b35b5ab96076652f771ad25fb6df8d5062: one pack beside the card, the
// licence and the card's banner. One model, served by Basalt.
func TestBasaltPackRepositoryIsOneModel(t *testing.T) {
	files := memory(map[string]string{
		".gitattributes":             "*.basalt filter=lfs",
		"LICENSE":                    "Apache License",
		"README.md":                  "# Qwen4-35B-A3B for Basalt, on Blackwell\n",
		"Qwen4-35B-A3B-NVFP4.basalt": "pack",
		"assets/basalt-banner.png":   "png",
	})
	r, err := Parse(context.Background(), Input{Path: "."}, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Entries) != 1 {
		t.Fatalf("entries = %+v, want exactly one", r.Entries)
	}
	e := r.Entries[0]
	if e.Format != "basalt" || e.Path != "." || e.Incomplete || len(e.Missing) != 0 {
		t.Fatalf("entry = %+v", e)
	}
	if want := []string{"Qwen4-35B-A3B-NVFP4.basalt"}; !slices.Equal(e.Files, want) {
		t.Fatalf("files = %v, want %v", e.Files, want)
	}
	for _, issue := range r.Issues {
		if issue.Code == unrecognizedModelIssue {
			t.Errorf("recognized directory still reports %+v", issue)
		}
	}
}

// A directory without a pack is left to the other rules.
func TestBasaltRuleNeedsAPack(t *testing.T) {
	r, err := Parse(context.Background(), Input{Path: "."}, memory(map[string]string{
		"README.md": "# Basalt", "Qwen4.basalt.part": "partial",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(r.Entries, func(e Entry) bool { return e.Format == "basalt" }) {
		t.Fatalf("entries = %+v, want no basalt entry", r.Entries)
	}
}
