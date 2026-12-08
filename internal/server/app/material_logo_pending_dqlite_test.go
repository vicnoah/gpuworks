//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// GWKS-609 on three native members: one member writes a model logo and
// commits its reference, which every member sees at once. Until that member's
// next full pass publishes the bytes, the others have not received them. No
// member closes in that window, and the next pass brings the logo to all.
func TestNativeRegisteredModelLogoStaysPendingUntilItsSourcePublishes(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	f, _, _ := newAliasBootstrapMaterialFixture(t, ctx, []string{"127.0.0.1", "127.0.0.2", "127.0.0.3"})
	pass := func(i int, installed string) error {
		return replicateRequiredMaterials(ctx, f.bundles[i].dataDir, f.stores[i], f.bundles[i], installed, installed == "", func() {}, enrollmentNativeLog())
	}
	pointer := func(i int) store.MaterialManifestRecord {
		t.Helper()
		record, err := f.stores[i].MaterialManifestBySource(ctx, int64(f.databases[i].ID))
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	selfCheck := func(i int) error {
		t.Helper()
		sourceID, sourceKey, expected, members, err := materialSenderMembers(ctx, f.stores[i], f.bundles[i])
		if err != nil {
			t.Fatal(err)
		}
		_, err = checkMaterialReplicationRestart(ctx, f.bundles[i].dataDir, f.stores[i], f.bundles[i], sourceID, sourceKey, expected, members)
		return err
	}
	ready := func(i int) {
		t.Helper()
		ok, err := checkJoinedStoreMaterialReadiness(ctx, f.stores[i], f.bundles[i], f.databases[i].ID, Config{DataDir: f.bundles[i].dataDir})
		if err != nil || !ok {
			t.Fatalf("member %d lost its readiness proof: ready=%v err=%v", i, ok, err)
		}
	}
	for i := range f.bundles {
		if err := pass(i, ""); err != nil {
			t.Fatalf("initial publication of member %d: %v", i, err)
		}
	}
	published := []store.MaterialManifestRecord{pointer(0), pointer(1), pointer(2)}

	// The registering member writes the logo, then commits the reference.
	body := []byte("ModelScope avatar of Qwen/Qwen2.5-3B-Instruct")
	name := materialTestDigest(body) + ".jpg"
	for i, bundle := range f.bundles {
		if err := os.MkdirAll(filepath.Join(bundle.dataDir, "model-logos"), 0755); err != nil {
			t.Fatalf("member %d logo directory: %v", i, err)
		}
	}
	if err := os.WriteFile(filepath.Join(f.bundles[0].dataDir, "model-logos", name), body, 0644); err != nil {
		t.Fatal(err)
	}
	if err := f.stores[0].DB().WithContext(ctx).Create(&store.Model{Source: "modelscope", SourceID: "Qwen/Qwen2.5-3B-Instruct", Revision: "main", Name: "Qwen2.5-3B-Instruct", LogoPath: name}).Error; err != nil {
		t.Fatal(err)
	}

	// The followers see the reference without the bytes.
	for _, i := range []int{1, 2} {
		if err := selfCheck(i); err != nil {
			t.Fatalf("follower %d self-check on an unreceived logo: %v", i, err)
		}
		if err := pass(i, published[i].Digest); err != nil {
			t.Fatalf("follower %d pass on an unreceived logo closes=%v: %v", i, materialReplicationFailureInvalidates(err), err)
		}
		if got := pointer(i); got.Digest != published[i].Digest {
			t.Fatalf("follower %d republished without receiving anything", i)
		}
		ready(i)
	}
	// The registering member's own check runs before its pass.
	if err := selfCheck(0); !errors.Is(err, errMaterialInventoryUnpublished) || materialReplicationFailureInvalidates(err) {
		t.Fatalf("source self-check on its new logo closes=%v: %v", materialReplicationFailureInvalidates(err), err)
	}
	ready(0)

	// Its pass publishes and installs the logo on the other members.
	if err := pass(0, published[0].Digest); err != nil {
		t.Fatalf("source pass after registering a logo: %v", err)
	}
	if got := pointer(0); got.Digest == published[0].Digest {
		t.Fatal("source did not republish its new logo")
	}
	for i, bundle := range f.bundles {
		if got, err := os.ReadFile(filepath.Join(bundle.dataDir, "model-logos", name)); err != nil || string(got) != string(body) {
			t.Fatalf("member %d logo after the source's pass: %q %v", i, got, err)
		}
	}
	for _, i := range []int{1, 2} {
		inventory, err := InspectRequiredMaterials(ctx, f.bundles[i].dataDir, f.stores[i])
		if err != nil || len(inventory.Pending) != 0 || !slices.ContainsFunc(inventory.Files, func(file MaterialFile) bool { return file.Class == MaterialModelLogo }) {
			t.Fatalf("follower %d inventory after receiving the logo: %+v %v", i, inventory, err)
		}
		if err := pass(i, published[i].Digest); err != nil {
			t.Fatalf("follower %d pass after receiving the logo: %v", i, err)
		}
	}
	for i := range f.bundles {
		ready(i)
		if err := selfCheck(i); err != nil {
			t.Fatalf("member %d self-check after every member published the logo: %v", i, err)
		}
	}

	// The source then loses the logo it published while the reference stays.
	// That is lost material, not pending replication: a forced pass, which
	// runs without the self-check, must not republish without it.
	republished := pointer(0)
	if err := os.Remove(filepath.Join(f.bundles[0].dataDir, "model-logos", name)); err != nil {
		t.Fatal(err)
	}
	err := pass(0, "")
	if err == nil || !materialReplicationFailureInvalidates(err) || !strings.Contains(err.Error(), "published model-logo material model-logos/"+name+" is missing locally") {
		t.Fatalf("source pass after losing its published logo closes=%v: %v", materialReplicationFailureInvalidates(err), err)
	}
	if got := pointer(0); got.Digest != republished.Digest {
		t.Fatal("source republished without the logo it had published")
	}
	if err := selfCheck(0); err == nil || errors.Is(err, errMaterialInventoryUnpublished) || !materialReplicationFailureInvalidates(err) {
		t.Fatalf("source self-check after losing its published logo: %v", err)
	}
}
