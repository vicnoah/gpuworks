//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// GWKS-893 on three native members. A follower cannot reach the database
// leader's material endpoint (one way: the leader still reaches it), and
// while it cannot, its own identity material changes (a renewed or reissued
// certificate, here a recorded storage tier, which rewrites the same
// cluster-enrollment directory). Its next pass verifies the other follower
// only. Before the fix that was a majority, the new pointer was committed,
// and the leader, which never received those bytes, failed its proof at
// received_manifest and closed business for the whole cluster until the path
// came back. A publication that the leader has not verified is not
// committed: the follower's pass stays pending, the leader's proof keeps
// standing on the follower's previous publication, and once the path is back
// the next pass publishes with the leader's receipt.
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 go test -tags dqlite,nosqlite3 -count=1 \
//	  -run TestNativeFollowerPublicationWaitsForTheLeadersReceipt ./internal/server/app
func TestNativeFollowerPublicationWaitsForTheLeadersReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Second)
	defer cancel()
	f, _, _ := newAliasBootstrapMaterialFixture(t, ctx, []string{"127.0.0.1", "127.0.0.2", "127.0.0.3"})
	pass := func(i int) error {
		return replicateRequiredMaterials(ctx, f.bundles[i].dataDir, f.stores[i], f.bundles[i], "", true, enrollmentNativeLog())
	}
	for i := range f.bundles {
		var err error
		// Setup only: on a loaded machine a peer may answer that the
		// manifest changed while it checked; the next pass completes it.
		for range 3 {
			if err = pass(i); err == nil {
				break
			}
		}
		if err != nil {
			t.Fatalf("initial publication of member %d: %v", i, err)
		}
	}
	lead := f.leaderIndex(t, ctx)
	follower, other := (lead+1)%3, (lead+2)%3
	pointer := func(i int) store.MaterialManifestRecord {
		t.Helper()
		record, err := f.stores[lead].MaterialManifestBySource(ctx, int64(f.databases[i].ID))
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	ready := func(i int, when string) {
		t.Helper()
		ok, err := checkJoinedStoreMaterialReadiness(ctx, f.stores[i], f.bundles[i], f.databases[i].ID, Config{DataDir: f.bundles[i].dataDir})
		if err != nil || !ok {
			t.Fatalf("%s: member %d (leader %d) lost its proof: ready=%v err=%v", when, i, lead, ok, err)
		}
	}
	ready(lead, "before the block")
	before := pointer(follower)

	// The follower's requests to the leader's material endpoint go
	// unanswered; every other request, the leader's to the follower
	// included, is answered.
	blocked := 0
	f.mu.Lock()
	f.intercept = func(index int, _ http.ResponseWriter, r *http.Request) bool {
		if index != lead || r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			return false
		}
		key, err := f.bundles[follower].trust.VerifyMember(r.TLS.PeerCertificates[0], time.Now().UTC())
		if err != nil || key != f.keys[follower] {
			return false
		}
		f.mu.Lock()
		blocked++
		f.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	f.mu.Unlock()
	tier, err := storagetier.Parse(fmt.Sprintf("slow-storage@%dms", 77))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordStorageTier(f.bundles[follower].dataDir, tier); err != nil {
		t.Fatal(err)
	}

	err = pass(follower)
	if !errors.Is(err, store.ErrMaterialManifestNoMajority) {
		t.Fatalf("pass of the follower that cannot reach the leader: %v", err)
	}
	if materialReplicationFailureInvalidates(err) {
		t.Fatalf("a publication the leader has not verified is taken for a finding about the follower: %v", err)
	}
	f.mu.Lock()
	refused := blocked
	f.mu.Unlock()
	if refused == 0 {
		t.Fatal("the follower's pass never asked the leader")
	}
	if after := pointer(follower); after != before {
		t.Fatalf("the follower published without the leader's receipt: before %+v, after %+v", before, after)
	}
	ready(lead, "during the block")
	ready(other, "during the block")

	// The path is back: the next pass publishes, with the leader's receipt.
	f.mu.Lock()
	f.intercept = nil
	f.mu.Unlock()
	var lastErr error
	for range 3 {
		if lastErr = pass(follower); lastErr == nil {
			break
		}
	}
	if lastErr != nil {
		t.Fatalf("pass of the follower after the block: %v", lastErr)
	}
	published := pointer(follower)
	if published == before {
		t.Fatal("the follower's changed identity was not published after the block")
	}
	var receipts int64
	if err := f.stores[lead].DB().WithContext(ctx).Model(&store.MaterialRemoteReceipt{}).Where("digest = ? AND member_id = ?", published.Digest, int64(f.databases[lead].ID)).Count(&receipts).Error; err != nil || receipts != 1 {
		t.Fatalf("the leader's receipt of the new publication: %d %v", receipts, err)
	}
	ready(lead, "after the block")
	ready(other, "after the block")
}
