//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// GWKS-453: a member that joins while a serving member proves its material
// appears in the proof's closing grant. The proof took the longer list as a
// negative answer, latched it, and the member stopped serving for the join.
// A list that only grew, like one that only shrank, is no verdict: the next
// proof reads the new list. A known member whose record changed still is
// (ADR 0095 decision 16).
func TestAMemberJoiningDuringAProofIsNoVerdict(t *testing.T) {
	member := func(id uint64, key string) store.ClusterTransportMember {
		return store.ClusterTransportMember{ID: id, Address: "127.0.0.1:9001", Role: "voter", KeyFingerprint: key, EnrollmentOrigin: "https://m.invalid"}
	}
	previous := []store.ClusterTransportMember{member(1, "k1"), member(2, "k2"), member(3, "k3")}
	joined := append(append([]store.ClusterTransportMember{}, previous...), store.ClusterTransportMember{ID: 4, Role: "spare", KeyFingerprint: "k4", EnrollmentOrigin: "https://d.invalid"})
	rekeyed := []store.ClusterTransportMember{member(1, "k1"), member(2, "other"), member(3, "k3"), member(4, "k4")}
	replaced := []store.ClusterTransportMember{member(1, "k1"), member(3, "k3"), member(4, "k4"), member(5, "k5")}
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		current     []store.ClusterTransportMember
		interrupted bool
	}{
		{"a member joined", joined, true},
		{"a member left", previous[:2], true},
		{"a known member's key changed beside a new one", rekeyed, false},
		{"a member was replaced", replaced, false},
	} {
		interrupted, err := materialMembershipInterrupted(ctx, nil, previous, tc.current)
		if interrupted != tc.interrupted || (interrupted && !errors.Is(err, context.DeadlineExceeded)) || (!interrupted && err != nil) {
			t.Errorf("%s: interrupted=%v err=%v, want interrupted=%v", tc.name, interrupted, err, tc.interrupted)
		}
		if tc.interrupted && !store.ProofUnanswered.Unanswered(err) {
			t.Errorf("%s: %v is not classified as no answer", tc.name, err)
		}
	}

	record := func(source string) store.MaterialManifestRecord {
		return store.MaterialManifestRecord{ClusterID: "c", SourceKey: source, Digest: source + "-digest", Bytes: 10}
	}
	read := map[uint64]store.MaterialManifestRecord{1: record("k1"), 2: record("k2")}
	for _, tc := range []struct {
		name   string
		latest map[uint64]store.MaterialManifestRecord
		grew   bool
	}{
		{"a joined member published", map[uint64]store.MaterialManifestRecord{1: record("k1"), 2: record("k2"), 4: record("k4")}, true},
		{"unchanged", read, false},
		{"a source republished beside a new one", map[uint64]store.MaterialManifestRecord{1: record("k1"), 2: record("changed"), 4: record("k4")}, false},
		{"a source withdrew", map[uint64]store.MaterialManifestRecord{1: record("k1")}, false},
	} {
		if got := materialPointersOnlyGrew(read, tc.latest); got != tc.grew {
			t.Errorf("pointers %s: grew=%v, want %v", tc.name, got, tc.grew)
		}
	}
	if interrupted, err := materialProofInterrupted(ctx, proofStagePointersChangedDuringProof); interrupted || !store.ProofUnanswered.Unanswered(err) {
		t.Fatalf("a newly published source = %v, %v, want no answer", interrupted, err)
	}
}
