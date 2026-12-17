//go:build linux && dqlite

package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// A caller that judges before any pass began (a cycle run outside the
// replication loop) judges as the first pass: the first sighting, then a
// stable file after the next pass.
func TestMaterialScanStabilityJudgesBeforeTheFirstPass(t *testing.T) {
	var s materialScanStability
	facts := map[string]materialScanFacts{"dl/agent": {digest: "a", size: 1, modTime: time.Unix(1700000000, 0)}}
	if stable, reached := s.judge(facts); len(stable) != 0 || len(reached) != 0 {
		t.Fatalf("judgment before any pass: stable=%v reached=%v, want neither", stable, reached)
	}
	s.begin()
	if stable, _ := s.judge(facts); !slices.Equal(stable, []string{"dl/agent"}) {
		t.Fatalf("the next pass: stable=%v, want dl/agent", stable)
	}
}

// A file is stable when two consecutive passes saw the same facts of it;
// the self-checks within one pass are one sighting. A file that keeps
// changing is reported once it has done so for materialUnstablePasses
// passes in a row, and a file that matches its publication again is
// forgotten (ADR 0148 decision 3).
func TestMaterialScanStabilityNeedsTwoEqualSightings(t *testing.T) {
	var s materialScanStability
	at := time.Unix(1700000000, 0)
	facts := func(digest string, mod int) materialScanFacts {
		return materialScanFacts{digest: digest, size: 10, modTime: at.Add(time.Duration(mod) * time.Second)}
	}
	s.begin()
	if stable, reached := s.judge(map[string]materialScanFacts{"master.key": facts("a", 0)}); len(stable) != 0 || len(reached) != 0 {
		t.Fatalf("first sighting: stable=%v reached=%v, want neither", stable, reached)
	}
	// The same pass judging again is not a second sighting.
	if stable, _ := s.judge(map[string]materialScanFacts{"master.key": facts("a", 0)}); len(stable) != 0 {
		t.Fatalf("a second check within one pass: stable=%v, want none", stable)
	}
	s.begin()
	if stable, _ := s.judge(map[string]materialScanFacts{"master.key": facts("a", 0)}); !slices.Equal(stable, []string{"master.key"}) {
		t.Fatalf("second equal pass: stable=%v, want master.key", stable)
	}
	// Changing on every pass: unstable, reported once at the third, however
	// often each pass judges.
	var reports []string
	for i := 1; i <= 5; i++ {
		s.begin()
		for range 3 {
			stable, reached := s.judge(map[string]materialScanFacts{"master.key": facts("b", i)})
			if len(stable) != 0 {
				t.Fatalf("pass %d: a changing file was stable", i)
			}
			reports = append(reports, reached...)
		}
		if got := s.unstableCount(); (i >= materialUnstablePasses) != (got == 1) {
			t.Fatalf("pass %d: unstable count %d", i, got)
		}
	}
	if !slices.Equal(reports, []string{"master.key"}) {
		t.Fatalf("reports %v, want master.key once", reports)
	}
	// An absent file is a fact too.
	s.begin()
	s.judge(map[string]materialScanFacts{"dl/agent": {absent: true}})
	s.begin()
	if stable, _ := s.judge(map[string]materialScanFacts{"dl/agent": {absent: true}}); !slices.Equal(stable, []string{"dl/agent"}) {
		t.Fatalf("an absent file seen absent in two passes: stable=%v", stable)
	}
	// Matching the publication again forgets the file: differing once more
	// afterwards is a first sighting.
	s.begin()
	s.judge(nil)
	if s.unstableCount() != 0 {
		t.Fatalf("nothing differs, yet %d files stay unstable", s.unstableCount())
	}
	s.begin()
	if stable, _ := s.judge(map[string]materialScanFacts{"dl/agent": {absent: true}}); len(stable) != 0 {
		t.Fatalf("a file that matched its publication in between was stable at once: %v", stable)
	}
}

// GWKS-884. A trust-root file that differs from this member's publication is
// a finding only once two self-checks saw the same bytes: while it is being
// written the check is pending and closes nothing, and a stable difference
// still closes.
//
//	go test -tags dqlite,linux,tenantguard -count=1 -run TestOwnMaterialDifferenceClosesOnlyOnceStable ./internal/server/app
func TestOwnMaterialDifferenceClosesOnlyOnceStable(t *testing.T) {
	root, st, _, _ := inventoryIdentityStagingFixture(t)
	const memberID = 7
	key := strings.Repeat("b", 64)
	expected := store.ClusterIdentity{ClusterID: strings.Repeat("a", 32)}
	inventory, err := InspectRequiredMaterials(t.Context(), root, st)
	if err != nil {
		t.Fatal(err)
	}
	local, err := persistLocalMaterialInventory(t.Context(), root, st, memberID, inventory)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := buildMaterialManifest(root, inventory, local, expected, memberID, key)
	if err != nil {
		t.Fatal(err)
	}
	var manifest materialManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	replicas := filepath.Join(root, "material-replicas")
	var stability materialScanStability
	judgeInPass := func(newPass bool) error {
		t.Helper()
		if newPass {
			stability.begin()
		}
		scan, err := InspectRequiredMaterials(t.Context(), root, st)
		if err != nil {
			t.Fatal(err)
		}
		return judgeOwnMaterialAgainstPublication(root, scan, manifest, raw, replicas, expected, memberID, key, &stability)
	}
	judge := func() error { t.Helper(); return judgeInPass(true) }
	if err := judge(); err != nil {
		t.Fatalf("unchanged material: %v", err)
	}
	masterKey := filepath.Join(root, "master.key")
	write := func(content string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(masterKey, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(masterKey, at, at); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now().Add(-time.Hour)
	write("half written", start)
	err = judge()
	if !errors.Is(err, errMaterialOwnRewritten) || materialReplicationFailureInvalidates(err) {
		t.Fatalf("first sight of a changed master key: %v, want pending errMaterialOwnRewritten", err)
	}
	write("fully written", start.Add(time.Second))
	if err := judge(); !errors.Is(err, errMaterialOwnRewritten) {
		t.Fatalf("a master key changed again: %v, want pending", err)
	}
	// The periodic check reads the files again later in the same pass,
	// after asking the peers: one pass is one sighting, still pending.
	if err := judgeInPass(false); !errors.Is(err, errMaterialOwnRewritten) {
		t.Fatalf("a master key judged twice in one pass: %v, want pending", err)
	}
	err = judge()
	if err == nil || errors.Is(err, errMaterialOwnRewritten) || !materialReplicationFailureInvalidates(err) {
		t.Fatalf("a master key that settled on other bytes: %v, want a closing finding", err)
	}
	// Restored to the published bytes, the record forgets it.
	write("inventory fixture master", start.Add(2*time.Second))
	if err := judge(); err != nil {
		t.Fatalf("restored master key: %v", err)
	}
	if stability.unstableCount() != 0 {
		t.Fatal("a restored file stayed unstable")
	}
}
