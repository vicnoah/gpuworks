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

// A model registered on the leader commits its logo reference through the
// replicated database before any member has published the bytes (ADR 0095).
// A follower that has not received them yet holds a pending reference, not a
// verdict about its material.
func TestMaterialInventoryLeavesAnUnreceivedModelLogoPending(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "gpuworks.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := os.WriteFile(filepath.Join(root, "master.key"), []byte("master"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "model-logos"), 0700); err != nil {
		t.Fatal(err)
	}
	present := []byte("logo this member already holds")
	presentName := materialTestDigest(present) + ".png"
	if err := os.WriteFile(filepath.Join(root, "model-logos", presentName), present, 0600); err != nil {
		t.Fatal(err)
	}
	unreceived := materialTestDigest([]byte("logo only the leader holds")) + ".jpg"
	for i, name := range []string{presentName, unreceived} {
		if err := st.DB().Create(&store.Model{Source: "modelscope", SourceID: "pending/" + name, Revision: "main", Name: name, LogoPath: name}).Error; err != nil {
			t.Fatalf("model %d: %v", i, err)
		}
	}
	inventory, err := InspectRequiredMaterials(t.Context(), root, st)
	if err != nil {
		t.Fatalf("an unreceived model logo failed the scan: %v", err)
	}
	logos := slices.DeleteFunc(slices.Clone(inventory.Files), func(file MaterialFile) bool { return file.Class != MaterialModelLogo })
	if len(logos) != 1 || logos[0].Path != filepath.Join(root, "model-logos", presentName) || logos[0].SHA256 != materialTestDigest(present) {
		t.Fatalf("model logo inventory = %+v, want only the held logo", logos)
	}
	if want := []string{"model-logos/" + unreceived}; !slices.Equal(inventory.Pending, want) {
		t.Fatalf("pending references = %q, want %q", inventory.Pending, want)
	}
	local, err := persistLocalMaterialInventory(t.Context(), root, st, 7, inventory)
	if err != nil {
		t.Fatal(err)
	}
	identity := store.ClusterIdentity{ClusterID: strings.Repeat("a", 32)}
	raw, err := buildMaterialManifest(root, inventory, local, identity, 7, strings.Repeat("b", 64))
	if err != nil {
		t.Fatalf("a member with a pending logo could not publish what it holds: %v", err)
	}
	if strings.Contains(string(raw), unreceived) {
		t.Fatal("the manifest listed bytes this member does not hold")
	}

	// The window never hides a reference that is not a plain managed file.
	outside := filepath.Join(t.TempDir(), "outside.png")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "model-logos", unreceived)); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectRequiredMaterials(t.Context(), root, st); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("a linked logo was accepted or left pending: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "model-logos", unreceived)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing.png"), filepath.Join(root, "model-logos", unreceived)); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectRequiredMaterials(t.Context(), root, st); err == nil {
		t.Fatal("a dangling logo link was left pending")
	}
	if err := os.Remove(filepath.Join(root, "model-logos", unreceived)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "model-logos", unreceived), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectRequiredMaterials(t.Context(), root, st); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("a directory at a logo path was accepted or left pending: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "model-logos", unreceived)); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.Model{Source: "modelscope", SourceID: "pending/escape", Revision: "main", Name: "escape", LogoPath: "../escape.png"}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := InspectRequiredMaterials(t.Context(), root, st); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("an escaping logo reference was left pending: %v", err)
	}
}

// The leader writes a new logo and commits its reference; its own periodic
// check then runs before the pass that copies the bytes into its canonical
// store and republishes. That difference is the pass's work, not a verdict.
func TestMaterialSelfCheckLeavesAnUnpublishedModelLogoToTheNextPass(t *testing.T) {
	f := newRestartMaterialFixture(t, "")
	body := []byte("freshly registered model logo")
	name := materialTestDigest(body) + ".jpg"
	if err := os.MkdirAll(filepath.Join(f.root, "model-logos"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "model-logos", name), body, 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().Create(&store.Model{Source: "modelscope", SourceID: "Qwen/Qwen2.5-3B-Instruct", Revision: "main", Name: "Qwen2.5-3B-Instruct", LogoPath: name}).Error; err != nil {
		t.Fatal(err)
	}
	pointer, err := f.check(t.Context())
	if err == nil || pointer != (store.MaterialManifestRecord{}) {
		t.Fatalf("an unpublished logo restored the old publication: %+v %v", pointer, err)
	}
	if !errors.Is(err, errMaterialInventoryUnpublished) {
		t.Fatalf("self-check error = %v, want the unpublished answer", err)
	}
	if materialReplicationFailureInvalidates(err) {
		t.Fatalf("an unpublished logo closed the member: %v", err)
	}
	if f.transfers.Load() != 0 {
		t.Fatal("the self-check transferred bytes")
	}
}

// A follower whose database already references a logo it has not received
// keeps answering for what it published: its own check passes.
func TestMaterialSelfCheckOfAMemberWithAnUnreceivedLogoPasses(t *testing.T) {
	f := newRestartMaterialFixture(t, "")
	name := materialTestDigest([]byte("logo only the leader holds")) + ".jpg"
	if err := f.st.DB().Create(&store.Model{Source: "modelscope", SourceID: "Qwen/Qwen2.5-3B-Instruct", Revision: "main", Name: "Qwen2.5-3B-Instruct", LogoPath: name}).Error; err != nil {
		t.Fatal(err)
	}
	pointer, err := f.check(t.Context())
	if err != nil || pointer != f.pointer {
		t.Fatalf("an unreceived logo failed the member's own check: %+v %v", pointer, err)
	}
}

// Published bytes stay binding: changed, missing or retargeted bytes at a
// published logo path close the member, and so does a removed reference whose
// published consumer file also disappeared.
func TestMaterialSelfCheckStillRejectsChangedPublishedLogoBytes(t *testing.T) {
	logoPath := func(t *testing.T, f *restartMaterialFixture) string {
		t.Helper()
		var model store.Model
		if err := f.st.DB().Where("source_id = ?", "restart/published-logo").First(&model).Error; err != nil {
			t.Fatal(err)
		}
		return filepath.Join(f.root, "model-logos", model.LogoPath)
	}
	t.Run("unchanged", func(t *testing.T) {
		f := newRestartMaterialFixture(t, "published-logo")
		if pointer, err := f.check(t.Context()); err != nil || pointer != f.pointer {
			t.Fatalf("published logo fixture: %+v %v", pointer, err)
		}
	})
	for _, change := range []string{"bytes", "missing", "removed-reference-and-file"} {
		t.Run(change, func(t *testing.T) {
			f := newRestartMaterialFixture(t, "published-logo")
			path := logoPath(t, f)
			switch change {
			case "bytes":
				if err := os.WriteFile(path, []byte("rewritten logo bytes"), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "removed-reference-and-file":
				if err := f.st.DB().Where("source_id = ?", "restart/published-logo").Delete(&store.Model{}).Error; err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			_, err := f.check(t.Context())
			if err == nil || errors.Is(err, errMaterialInventoryUnpublished) || !materialReplicationFailureInvalidates(err) {
				t.Fatalf("changed published logo was not a verdict: %v", err)
			}
		})
	}
	t.Run("removed-reference", func(t *testing.T) {
		f := newRestartMaterialFixture(t, "published-logo")
		if err := f.st.DB().Where("source_id = ?", "restart/published-logo").Delete(&store.Model{}).Error; err != nil {
			t.Fatal(err)
		}
		_, err := f.check(t.Context())
		if !errors.Is(err, errMaterialInventoryUnpublished) || materialReplicationFailureInvalidates(err) {
			t.Fatalf("a deleted model's logo reference closed the member: %v", err)
		}
	})
}

// The unpublished answer is pending only on its own; joined to a verdict it
// closes like any other joined cause.
func TestMaterialUnpublishedInventoryIsPendingOnlyAlone(t *testing.T) {
	if materialReplicationFailureInvalidates(errMaterialInventoryUnpublished) {
		t.Fatal("unpublished inventory closed the member")
	}
	if !materialReplicationFailureInvalidates(errors.Join(errMaterialInventoryUnpublished, errors.New("material digest differs"))) {
		t.Fatal("a verdict joined to unpublished inventory was hidden")
	}
}

// A pending reference is one no publication of this member covers. A path its
// own published manifest lists and that is gone locally is lost material.
func TestMaterialPendingReferenceListedInOwnPublicationIsLost(t *testing.T) {
	published := materialManifest{Files: []materialManifestFile{
		{Class: MaterialMasterSecret, Path: "master.key"},
		{Class: MaterialModelLogo, Path: "model-logos/published.png"},
	}}
	if err := checkMaterialPendingUnpublished([]string{"model-logos/new.jpg"}, published); err != nil {
		t.Fatalf("an unpublished pending reference was rejected: %v", err)
	}
	err := checkMaterialPendingUnpublished([]string{"model-logos/new.jpg", "model-logos/published.png"}, published)
	if err == nil || !materialReplicationFailureInvalidates(err) || !strings.Contains(err.Error(), "model-logos/published.png") {
		t.Fatalf("a lost published logo was left pending: %v", err)
	}
}
