//go:build linux && dqlite

package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/benchexec"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// GWKS-865 on three native members: a server-origin benchmark that keeps
// detail runs on one member. That member publishes each point's detail file
// and then commits its reference, which every member sees at once. Until the
// writer's next full pass publishes the bytes the others have not received
// them, and until each of them has passed again its own publication does not
// list them. No member closes in either window (ADR 0095 decision 5, step 2
// for benchmark detail), and the passes bring the file to every member.
//
// The fixture's members have different data directories, so the row names the
// file by its plain name; on a real cluster the members share one data path
// and the writer's absolute path names the same file.
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 go test -tags=dqlite,nosqlite3 -run TestNativeBenchmarkDetailStaysPendingUntilEverySourcePublishes ./internal/server/app/
func TestNativeBenchmarkDetailStaysPendingUntilEverySourcePublishes(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	f, _, _ := newAliasBootstrapMaterialFixture(t, ctx, []string{"127.0.0.1", "127.0.0.2", "127.0.0.3"})
	pass := func(i int, installed string) error {
		return replicateRequiredMaterials(ctx, f.bundles[i].dataDir, f.stores[i], f.bundles[i], installed, installed == "", enrollmentNativeLog())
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
	ready := func(i int, when string) {
		t.Helper()
		ok, err := checkJoinedStoreMaterialReadiness(ctx, f.stores[i], f.bundles[i], f.databases[i].ID, Config{DataDir: f.bundles[i].dataDir})
		if err != nil || !ok {
			t.Fatalf("member %d lost its readiness proof %s: ready=%v err=%v", i, when, ok, err)
		}
	}
	for i, bundle := range f.bundles {
		if err := os.MkdirAll(filepath.Join(bundle.dataDir, "benchmark-artifacts"), 0700); err != nil {
			t.Fatalf("member %d artifact directory: %v", i, err)
		}
	}
	run := &store.BenchmarkRun{Name: "server-origin keep-detail", LoadOrigin: "server", KeepDetail: true, State: "running"}
	if err := f.stores[0].DB().WithContext(ctx).Create(run).Error; err != nil {
		t.Fatal(err)
	}
	for i := range f.bundles {
		if err := pass(i, ""); err != nil {
			t.Fatalf("initial publication of member %d: %v", i, err)
		}
	}
	published := []store.MaterialManifestRecord{pointer(0), pointer(1), pointer(2)}
	for i := range f.bundles {
		ready(i, "before the benchmark wrote a point")
	}

	// The writer finishes a point: bytes first, then the reference
	// (ADR 0118 decision 4).
	root := filepath.Join(f.bundles[0].dataDir, "benchmark-artifacts")
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	fmt.Fprintf(gz, `{"version":1,"run_id":%d,"point_seq":1,"session_id":"s","turn":1}`+"\n", run.ID)
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	staged := benchexec.DetailStagingPath(root, run.ID, 1)
	if err := os.WriteFile(staged, compressed.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	detail, err := benchexec.PublishDetail(root, run.ID, 1, staged)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(staged); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(detail)
	if err := f.stores[0].DB().WithContext(ctx).Create(&store.BenchmarkPoint{RunID: run.ID, Seq: 1, DetailPath: name}).Error; err != nil {
		t.Fatal(err)
	}

	// No publication lists the new reference yet.
	for i := range f.bundles {
		ready(i, "while no source has published the new detail")
	}
	for _, i := range []int{1, 2} {
		if err := selfCheck(i); err != nil {
			t.Fatalf("follower %d self-check on an unreceived detail: %v", i, err)
		}
		if err := pass(i, published[i].Digest); err != nil {
			t.Fatalf("follower %d pass on an unreceived detail closes=%v: %v", i, materialReplicationFailureInvalidates(err), err)
		}
		if got := pointer(i); got.Digest != published[i].Digest {
			t.Fatalf("follower %d republished without receiving anything", i)
		}
	}
	if err := selfCheck(0); !errors.Is(err, errMaterialInventoryUnpublished) || materialReplicationFailureInvalidates(err) {
		t.Fatalf("writer self-check on its new detail closes=%v: %v", materialReplicationFailureInvalidates(err), err)
	}

	// The writer's pass publishes the detail and installs it on the others.
	// Their own publications still predate the reference: the window in which
	// every member's proof used to fail until each of them passed again.
	if err := pass(0, published[0].Digest); err != nil {
		t.Fatalf("writer pass after a new detail: %v", err)
	}
	if got := pointer(0); got.Digest == published[0].Digest {
		t.Fatal("writer did not republish its new detail")
	}
	for i, bundle := range f.bundles {
		if got, err := os.ReadFile(filepath.Join(bundle.dataDir, "benchmark-artifacts", name)); err != nil || !bytes.Equal(got, compressed.Bytes()) {
			t.Fatalf("member %d detail after the writer's pass: %v", i, err)
		}
		ready(i, "after only the writer published the new detail")
	}

	// Each follower's pass then lists the received file in its own publication.
	for _, i := range []int{1, 2} {
		if err := selfCheck(i); !errors.Is(err, errMaterialInventoryUnpublished) || materialReplicationFailureInvalidates(err) {
			t.Fatalf("follower %d self-check after receiving the detail closes=%v: %v", i, materialReplicationFailureInvalidates(err), err)
		}
		if err := pass(i, published[i].Digest); err != nil {
			t.Fatalf("follower %d pass after receiving the detail: %v", i, err)
		}
		inventory, err := InspectRequiredMaterials(ctx, f.bundles[i].dataDir, f.stores[i])
		if err != nil || len(inventory.Pending) != 0 || !slices.ContainsFunc(inventory.Files, func(file MaterialFile) bool { return file.Class == MaterialBenchmarkDetail }) {
			t.Fatalf("follower %d inventory after receiving the detail: %+v %v", i, inventory, err)
		}
	}
	for i := range f.bundles {
		ready(i, "after every member published the new detail")
		if err := selfCheck(i); err != nil {
			t.Fatalf("member %d self-check after every member published the detail: %v", i, err)
		}
	}

	// A listed detail keeps every check: other bytes at its consumer path are
	// a verdict, in the proof and in the member's own check. A new file
	// replaces the path, so no canonical copy shares the changed bytes.
	consumer := filepath.Join(f.bundles[2].dataDir, "benchmark-artifacts", name)
	replace := func(body []byte) {
		t.Helper()
		if err := os.Remove(consumer); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(consumer, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	replace([]byte("other detail bytes"))
	// A definitive refusal: not ready, without the error an unanswered proof
	// returns. The proof after the restore below shows it was the bytes.
	if ok, err := checkJoinedStoreMaterialReadiness(ctx, f.stores[2], f.bundles[2], f.databases[2].ID, Config{DataDir: f.bundles[2].dataDir}); ok || err != nil {
		t.Fatalf("member 2 proof with other bytes at a listed detail: ready=%v err=%v, want a refusal", ok, err)
	}
	if err := selfCheck(2); err == nil || errors.Is(err, errMaterialInventoryUnpublished) || !materialReplicationFailureInvalidates(err) {
		t.Fatalf("member 2 self-check with other bytes at a listed detail closes=%v: %v", materialReplicationFailureInvalidates(err), err)
	}
	replace(compressed.Bytes())
	ready(2, "after its listed detail was restored")

	// A follower that then loses the detail it published has lost material:
	// that is still a verdict, and its forced pass must not republish
	// without the file.
	republished := pointer(1)
	if err := os.Remove(filepath.Join(f.bundles[1].dataDir, "benchmark-artifacts", name)); err != nil {
		t.Fatal(err)
	}
	err = pass(1, "")
	if err == nil || !materialReplicationFailureInvalidates(err) || !strings.Contains(err.Error(), "published benchmark-detail material benchmark-artifacts/"+name+" is missing locally") {
		t.Fatalf("follower pass after losing its published detail closes=%v: %v", materialReplicationFailureInvalidates(err), err)
	}
	if got := pointer(1); got.Digest != republished.Digest {
		t.Fatal("follower republished without the detail it had published")
	}
	if err := selfCheck(1); err == nil || errors.Is(err, errMaterialInventoryUnpublished) || !materialReplicationFailureInvalidates(err) {
		t.Fatalf("follower self-check after losing its published detail: %v", err)
	}
}
