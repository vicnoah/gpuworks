//go:build linux && dqlite

package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/benchexec"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// GWKS-865 through the production replication loop on three native members.
// The member running a server-origin keep-detail benchmark (member 0, as the
// leader is) writes a point's detail and commits its reference; its loop
// publishes the file and installs it on the others. Its admission never
// closes on the way: not on the reference, which no source has published
// yet, nor on its own publication (GWKS-800), nor on the other members'
// publications that do not list the file yet (ADR 0095 decisions 13 and 14).
// A member whose admission stays open keeps its business generation, and so
// the controller term that runs the benchmark. The other members' proofs
// hold too.
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 go test -tags dqlite,nosqlite3 -count=1 \
//	  -run TestNativeABenchmarkDetailClosesNoMemberThroughTheReplicationLoop ./internal/server/app
func TestNativeABenchmarkDetailClosesNoMemberThroughTheReplicationLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Second)
	defer cancel()
	f, _, _ := newAliasBootstrapMaterialFixture(t, ctx, []string{"127.0.0.1", "127.0.0.2", "127.0.0.3"})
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
		// Setup only: on a loaded machine a peer may answer that the
		// manifest changed while it checked; the next pass completes it.
		var err error
		for range 3 {
			if err = replicateRequiredMaterials(ctx, f.bundles[i].dataDir, f.stores[i], f.bundles[i], "", true, enrollmentNativeLog()); err == nil {
				break
			}
		}
		if err != nil {
			t.Fatalf("initial publication of member %d: %v", i, err)
		}
	}
	before, err := f.stores[0].MaterialManifestBySource(ctx, int64(f.databases[0].ID))
	if err != nil {
		t.Fatal(err)
	}
	m := startVetoMember(t, ctx, f)
	m.run(ctx)
	m.settle(t, ctx)
	closesBefore := len(m.causesSince(0))
	followersReady := func(when string) {
		t.Helper()
		for _, i := range []int{1, 2} {
			ok, err := checkJoinedStoreMaterialReadiness(ctx, f.stores[i], f.bundles[i], f.databases[i].ID, Config{DataDir: f.bundles[i].dataDir})
			if err != nil || !ok {
				t.Fatalf("member %d proof %s: ready=%v err=%v", i, when, ok, err)
			}
		}
	}

	// The benchmark finishes a point: bytes first, then the reference (ADR
	// 0118 decision 4). The writer stores its absolute path, which on a real
	// cluster's shared data path names the same file on every member; the
	// fixture members have their own data directories, so the row holds the
	// plain name (the absolute form is covered by
	// TestConsumerReferencesTakeAnUnlistedDetailAsPendingForItsSource).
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
	if ready, err := m.gate.Reprove(ctx); err != nil || !ready {
		t.Fatalf("writer proof before any source published the detail: ready=%v err=%v", ready, err)
	}
	followersReady("before any source published the detail")

	// Full passes come every five intervals; wait for the one that
	// publishes, then for the installation on both peers.
	for {
		current, err := f.stores[0].MaterialManifestBySource(ctx, int64(f.databases[0].ID))
		if err != nil {
			t.Fatal(err)
		}
		installed := current.Digest != before.Digest
		for _, bundle := range f.bundles[1:] {
			got, err := os.ReadFile(filepath.Join(bundle.dataDir, "benchmark-artifacts", name))
			installed = installed && err == nil && bytes.Equal(got, compressed.Bytes())
		}
		if installed {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the detail was not published and installed (pointer changed=%v, closes %v, pass failures %v)", current.Digest != before.Digest, m.causesSince(closesBefore), m.passFailures())
		case <-time.After(100 * time.Millisecond):
		}
	}
	m.passesEnd(t, ctx, 1)
	// The gate has no worker renewing it, so its proof may run out; that is
	// the only close allowed.
	if closes := m.causesSince(closesBefore); slices.ContainsFunc(closes, func(c admissionCloseCause) bool { return c != closeProofExpired }) {
		t.Fatalf("a benchmark detail closed the member that wrote it: %v (pass failures %v)", closes, m.passFailures())
	}
	// The followers have received the file but not yet republished: their
	// manifests do not list it, and no proof fails on that.
	if ready, err := m.gate.Reprove(ctx); err != nil || !ready {
		t.Fatalf("writer proof after its publication: ready=%v err=%v", ready, err)
	}
	followersReady("after only the writer published the detail")
}
