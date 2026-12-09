//go:build linux && dqlite

package app

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A benchmark detail reference that a source's manifest does not list is
// pending for that source (ADR 0095 decision 14). The writer stores the
// absolute path below its own data directory, so that is the shape checked
// here. A detail the manifest lists keeps every check, a path in another
// member's data directory and a reference of the wrong shape stay verdicts,
// and managed tokenizer references are unchanged.
func TestConsumerReferencesTakeAnUnlistedDetailAsPendingForItsSource(t *testing.T) {
	dataDir := t.TempDir()
	artifacts := filepath.Join(dataDir, "benchmark-artifacts")
	receiver := &materialReceiver{root: filepath.Join(dataDir, "material-replicas"), memberID: 2}
	name := "run-1-point-1-" + strings.Repeat("d", 64) + ".jsonl.gz"
	listed := func(class MaterialClass, path string) materialManifest {
		return materialManifest{Files: []materialManifestFile{{Class: class, Path: path, SHA256: strings.Repeat("e", 64), Bytes: 10}}}
	}
	for _, tc := range []struct {
		name      string
		detail    string
		tokenizer string
		manifest  materialManifest
		want      string
	}{
		{name: "unlisted detail below this data directory", detail: filepath.Join(artifacts, name)},
		{name: "unlisted detail by plain name", detail: name},
		{name: "listed detail", detail: filepath.Join(artifacts, name), manifest: listed(MaterialBenchmarkDetail, "benchmark-artifacts/"+name)},
		{name: "listed under another class", detail: filepath.Join(artifacts, name), manifest: listed(MaterialBenchmarkInput, "benchmark-artifacts/"+name), want: "absent from the current manifest"},
		{name: "unlisted detail in another member's data directory", detail: filepath.Join(t.TempDir(), "benchmark-artifacts", name), want: "still names another member's path"},
		{name: "listed detail in another member's data directory", detail: filepath.Join(t.TempDir(), "benchmark-artifacts", name), manifest: listed(MaterialBenchmarkDetail, "benchmark-artifacts/"+name), want: "still names another member's path"},
		{name: "detail below a subdirectory", detail: "sub/" + name, want: "not a plain file name"},
		{name: "detail in uncleaned form", detail: filepath.Join(artifacts, ".", name) + "/", want: "not canonical"},
		{name: "unlisted managed tokenizer", tokenizer: filepath.Join(artifacts, "tokenizer-pending.json"), want: "absent from the current manifest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(filepath.Join(t.TempDir(), "detail.db"), bus.New())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			run := &store.BenchmarkRun{Name: "detail", LoadOrigin: "server", KeepDetail: true, State: "running", TokenizerRef: tc.tokenizer}
			if err := st.DB().Create(run).Error; err != nil {
				t.Fatal(err)
			}
			if tc.detail != "" {
				if err := st.DB().Create(&store.BenchmarkPoint{RunID: run.ID, Seq: 1, DetailPath: tc.detail}).Error; err != nil {
					t.Fatal(err)
				}
			}
			err = checkMaterialConsumerReferences(t.Context(), st, receiver, tc.manifest)
			if tc.want == "" && err != nil {
				t.Fatalf("consumer references = %v, want no verdict", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("consumer references = %v, want %q", err, tc.want)
			}
		})
	}
}

// The inventory takes a detail with nothing at its path as pending, in the
// absolute form the writer stores. Anything at the path, a dangling link
// included, and a path leaving the artifact directory are not pending.
func TestInventoryTakesAnAbsentDetailAsPendingAndKeepsLinkAndEscapeVerdicts(t *testing.T) {
	name := "run-1-point-1-" + strings.Repeat("d", 64) + ".jsonl.gz"
	for _, tc := range []struct {
		name    string
		detail  func(artifacts string) string
		prepare func(t *testing.T, artifacts string)
		pending []string
		want    string
	}{
		{name: "absent by absolute path", detail: func(artifacts string) string { return filepath.Join(artifacts, name) }, pending: []string{"benchmark-artifacts/" + name}},
		{name: "absent by plain name", detail: func(string) string { return name }, pending: []string{"benchmark-artifacts/" + name}},
		{name: "dangling link at the path", detail: func(artifacts string) string { return filepath.Join(artifacts, name) }, prepare: func(t *testing.T, artifacts string) {
			if err := os.Symlink(filepath.Join(artifacts, "nowhere"), filepath.Join(artifacts, name)); err != nil {
				t.Fatal(err)
			}
		}, want: "dangling"},
		{name: "path leaving the artifact directory", detail: func(string) string { return "../" + name }, want: "escapes its managed directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			for name, body := range map[string]string{"master.key": "private master", "cluster-enrollment/ca.key": "private authority"} {
				path := filepath.Join(dataDir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			root, err := filepath.EvalSymlinks(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			artifacts := filepath.Join(root, "benchmark-artifacts")
			if err := os.MkdirAll(artifacts, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.prepare != nil {
				tc.prepare(t, artifacts)
			}
			st, err := store.Open(filepath.Join(t.TempDir(), "detail.db"), bus.New())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			run := &store.BenchmarkRun{Name: "detail", LoadOrigin: "server", KeepDetail: true, State: "running"}
			if err := st.DB().Create(run).Error; err != nil {
				t.Fatal(err)
			}
			if err := st.DB().Create(&store.BenchmarkPoint{RunID: run.ID, Seq: 1, DetailPath: tc.detail(artifacts)}).Error; err != nil {
				t.Fatal(err)
			}
			inventory, err := InspectRequiredMaterials(t.Context(), root, st)
			if tc.want == "" {
				if err != nil || !slices.Equal(inventory.Pending, tc.pending) || slices.ContainsFunc(inventory.Files, func(file MaterialFile) bool { return file.Class == MaterialBenchmarkDetail }) {
					t.Fatalf("inventory = %+v %v, want pending %v", inventory, err, tc.pending)
				}
				return
			}
			// A dangling link is an error that is neither missing nor
			// pending; its wording is the shared helper's, not pinned here.
			var missing *materialsMissingError
			if err == nil || errors.As(err, &missing) || (tc.want != "dangling" && !strings.Contains(err.Error(), tc.want)) || len(inventory.Pending) != 0 {
				t.Fatalf("inventory = %+v %v, want the verdict %q", inventory, err, tc.want)
			}
		})
	}
}
