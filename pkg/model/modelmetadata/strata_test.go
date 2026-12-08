package modelmetadata

import (
	"context"
	"os"
	"slices"
	"testing"
)

// strata-engine/Inkling-2-Mini-Strata at 5623ceb47d7a01db827460ce1c23e7818a75661b:
// the pack builds, both picture readers and the tokenizer files beside a
// config.json that names the base model. It is one model, read by Strata.
func TestStrataNativePacksAreOneModel(t *testing.T) {
	config, err := os.ReadFile("testdata/inkling-2-mini-strata-config.json")
	if err != nil {
		t.Fatal(err)
	}
	files := memory(map[string]string{
		"config.json":                     string(config),
		"Inkling-2-Mini-SQ-10.strata":     "pack",
		"Inkling-2-Mini-SQ-15.strata":     "pack",
		"Inkling-2-Mini-SQ-20.strata":     "pack",
		"Inkling-2-Mini-SQv2-20.strata":   "pack",
		"Inkling-2-Mini-Vision.strata":    "reader",
		"Inkling-2-Mini-Vision-v2.strata": "reader",
		"tokenizer.json":                  "{}",
		"tokenizer_config.json":           "{}",
		"special_tokens_map.json":         "{}",
		"chat_template.jinja":             "{{ messages }}",
		"SHA256SUMS.txt":                  "sums",
		"README.md":                       "# Inkling-2-Mini Strata packs\n",
		"assets/hero-dark.svg":            "<svg/>",
	})
	r, err := Parse(context.Background(), Input{Path: "."}, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Entries) != 1 {
		t.Fatalf("entries = %+v, want exactly one", r.Entries)
	}
	e := r.Entries[0]
	if e.Format != "strata" || e.Path != "." || e.Incomplete || len(e.Missing) != 0 {
		t.Fatalf("entry = %+v", e)
	}
	want := []string{"Inkling-2-Mini-SQ-10.strata", "Inkling-2-Mini-SQ-15.strata", "Inkling-2-Mini-SQ-20.strata",
		"Inkling-2-Mini-SQv2-20.strata", "Inkling-2-Mini-Vision-v2.strata", "Inkling-2-Mini-Vision.strata"}
	if !slices.Equal(e.Files, want) {
		t.Fatalf("files = %v, want %v", e.Files, want)
	}
	for _, issue := range r.Issues {
		if issue.Code == unrecognizedModelIssue {
			t.Errorf("recognized directory still reports %+v", issue)
		}
	}
}

// The same directory without any pack stays what it was: a Transformers
// configuration with no weights, reported as unrecognized.
func TestStrataRuleNeedsPacks(t *testing.T) {
	config, err := os.ReadFile("testdata/inkling-2-mini-strata-config.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Parse(context.Background(), Input{Path: "."}, memory(map[string]string{
		"config.json": string(config), "tokenizer.json": "{}",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Entries) != 0 {
		t.Fatalf("entries = %+v, want none", r.Entries)
	}
	if !slices.ContainsFunc(r.Issues, func(i Issue) bool { return i.Code == unrecognizedModelIssue }) {
		t.Fatalf("issues = %+v, want the unrecognized-model diagnosis", r.Issues)
	}
}
