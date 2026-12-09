//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// GWKS-782 on three native members: benchmark runs whose tokenizer is not a
// file the server keeps reach the replicated database. One is the bad row
// the create endpoint used to accept (a server-origin run naming a server
// path outside the artifact directory); the others are what the automatic
// tokenizer source writes every day (the target's engine, a node's own path).
// Before the fix each one failed every member's full pass and readiness
// proof, closing business on all three. Now none of them is material and no
// member closes, while a tokenizer uploaded to the artifact directory is
// still replicated to every member, and still closes its source when its
// published bytes are lost.
func TestNativeTokenizerReferencesThatAreNotServerFilesCloseNoMember(t *testing.T) {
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
	ready := func(i int) {
		t.Helper()
		ok, err := checkJoinedStoreMaterialReadiness(ctx, f.stores[i], f.bundles[i], f.databases[i].ID, Config{DataDir: f.bundles[i].dataDir})
		if err != nil || !ok {
			t.Fatalf("member %d lost its readiness proof: ready=%v err=%v", i, ok, err)
		}
	}
	for i := range f.bundles {
		// Setup only. While the fixture promotes its members to voters, the
		// leader can stall long enough that a receiver's check stops before
		// a verdict; its 503 says so with a code, and the pass then finds
		// too few members verified. The loop's next pass completes it, so
		// setup retries such an answer, and nothing else (GWKS-860).
		var err error
		for try := 1; try <= 3; try++ {
			if err = pass(i, ""); err == nil || !setupPublicationUnanswered(err) {
				break
			}
			t.Logf("initial publication of member %d, try %d: no verdict, retrying: %v", i, try, err)
		}
		if err != nil {
			t.Fatalf("initial publication of member %d: %v", i, err)
		}
	}
	published := []string{pointer(0).Digest, pointer(1).Digest, pointer(2).Digest}

	// The file exists, on the server, outside the artifact directory: the
	// reproduction from the ticket.
	outside := filepath.Join(t.TempDir(), "tokenizer.json")
	if err := os.WriteFile(outside, []byte(`{"model":{"vocab":{"a":0}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	runs := []store.BenchmarkRun{
		{Name: "typed server path", LoadOrigin: "server", TokenizerRef: outside, State: "pending"},
		{Name: "typed server path behind the engine", LoadOrigin: "server", TokenizerRef: "engine:" + outside, State: "pending"},
		{Name: "engine alone", LoadOrigin: "server", TokenizerRef: "engine:", State: "pending"},
		{Name: "engine before a repository", LoadOrigin: "server", TokenizerRef: "engine:hf://org/model", State: "pending"},
		{Name: "node path", LoadOrigin: "node-uuid", TokenizerRef: "/models/m/tokenizer.json", State: "pending"},
		{Name: "engine before a node path", LoadOrigin: "node-uuid", TokenizerRef: "engine:/models/m/tokenizer.json", State: "pending"},
		{Name: "malformed artifact name", LoadOrigin: "server", TokenizerRef: "artifact://../tokenizer-x.json", State: "pending"},
		{Name: "node path shaped like a server upload", LoadOrigin: "node-uuid", TokenizerRef: "/srv/benchmark-artifacts/tokenizer-x.json", State: "pending"},
		{Name: "unclean server upload path", LoadOrigin: "server", TokenizerRef: filepath.Join(f.bundles[0].dataDir, "benchmark-artifacts") + "/./tokenizer-x.json", State: "pending"},
	}
	for i := range runs {
		if err := f.stores[0].DB().WithContext(ctx).Create(&runs[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := range f.bundles {
		inventory, err := InspectRequiredMaterials(ctx, f.bundles[i].dataDir, f.stores[i])
		if err != nil {
			t.Fatalf("member %d inventory with non-material tokenizer rows: %v", i, err)
		}
		if slices.ContainsFunc(inventory.Files, func(file MaterialFile) bool { return file.Class == MaterialBenchmarkInput }) {
			t.Fatalf("member %d took a non-material tokenizer for benchmark input: %+v", i, inventory.Files)
		}
		if want := []uint{runs[0].ID, runs[1].ID, runs[6].ID, runs[8].ID}; !slices.Equal(inventory.UnmanagedTokenizerRuns, want) {
			t.Fatalf("member %d unmanaged server tokenizer runs = %v, want %v", i, inventory.UnmanagedTokenizerRuns, want)
		}
		if err := selfCheck(i); err != nil {
			t.Fatalf("member %d self-check with non-material tokenizer rows closes=%v: %v", i, materialReplicationFailureInvalidates(err), err)
		}
		if err := pass(i, published[i]); err != nil {
			t.Fatalf("member %d pass with non-material tokenizer rows closes=%v: %v", i, materialReplicationFailureInvalidates(err), err)
		}
		if got := pointer(i).Digest; got != published[i] {
			t.Fatalf("member %d republished for rows that name no material", i)
		}
	}
	for i := range f.bundles {
		ready(i)
	}

	// An uploaded tokenizer is still material: member 0 keeps it, references
	// it from a server-origin run, and its pass brings it to every member.
	// The fixture's members have different data directories, so the run
	// names it the portable way (artifact://); an absolute path of member 0
	// is another member's path on the others, a verdict as before.
	body := []byte(`{"model":{"vocab":{"uploaded":0}}}`)
	uploaded := filepath.Join(f.bundles[0].dataDir, "benchmark-artifacts", "tokenizer-782.json")
	if err := os.MkdirAll(filepath.Dir(uploaded), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uploaded, body, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := f.stores[0].DB().WithContext(ctx).Create(&store.BenchmarkRun{TenantID: store.DefaultTenantID, Name: "uploaded", LoadOrigin: "server", TokenizerRef: "artifact://tokenizer-782.json", State: "completed"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := pass(0, published[0]); err != nil {
		t.Fatalf("source pass after an upload: %v", err)
	}
	if pointer(0).Digest == published[0] {
		t.Fatal("source did not publish the uploaded tokenizer")
	}
	for i, bundle := range f.bundles {
		got, err := os.ReadFile(filepath.Join(bundle.dataDir, "benchmark-artifacts", "tokenizer-782.json"))
		if err != nil || string(got) != string(body) {
			t.Fatalf("member %d uploaded tokenizer after the source's pass: %q %v", i, got, err)
		}
	}
	// Each member's proof checks the run against every source's manifest,
	// so the others publish theirs with the received file before every
	// member proves again (the window ADR 0095 decision 5 step 2 closes).
	for _, i := range []int{1, 2} {
		if err := pass(i, published[i]); err != nil {
			t.Fatalf("member %d pass after receiving the uploaded tokenizer: %v", i, err)
		}
	}
	for i := range f.bundles {
		ready(i)
		if err := selfCheck(i); err != nil {
			t.Fatalf("member %d self-check after every member published the uploaded tokenizer: %v", i, err)
		}
	}

	// Narrowing what is material must not hide a real fault in what still
	// is. A managed reference whose published bytes are gone remains a
	// negative verdict (ADR 0095 decision 3): the source's pass refuses to
	// republish without the file.
	if err := os.Remove(uploaded); err != nil {
		t.Fatal(err)
	}
	if err := pass(0, ""); err == nil || !materialReplicationFailureInvalidates(err) {
		t.Fatalf("source pass after losing its published uploaded tokenizer closes=%v: %v", materialReplicationFailureInvalidates(err), err)
	}
	if err := selfCheck(0); err == nil || !materialReplicationFailureInvalidates(err) {
		t.Fatalf("source self-check after losing its published uploaded tokenizer: %v", err)
	}
}

// setupPublicationUnanswered reports a setup pass that ended without a
// verdict: a receiver answered MATERIAL_MANIFEST_INTERRUPTED, or refused
// before it inspected anything, or the pass found too few members verified
// because members answered so. A refusal about bytes, identity or the
// manifest is a verdict and fails the test at once.
func setupPublicationUnanswered(err error) bool {
	return materialManifestRefusalCode(err) == messages.ErrorMaterialManifestInterrupted || peerUnreachable(err) || errors.Is(err, store.ErrMaterialManifestNoMajority)
}
