package store

import (
	"context"
	"errors"
	"testing"
)

// A source that is not the database leader publishes only with the leader
// among the members that verified it (ADR 0095 decision 15). Every refusal
// is the same as too few receipts, so the pass stays pending and nothing
// closes the source; a cancelled caller gets its own error back.
func TestPublicationNeedsTheLeaderAmongItsReceiptsUnlessTheSourceLeads(t *testing.T) {
	const source, peer, leader = 1, 2, 3
	observe := func(id uint64, err error) *Store {
		return &Store{storeState: &storeState{currentClusterLeader: func(context.Context) (uint64, error) { return id, err }}}
	}
	for _, tc := range []struct {
		name     string
		store    *Store
		verified map[uint64]bool
		refused  bool
	}{
		{"no live leader observation", &Store{storeState: &storeState{}}, map[uint64]bool{peer: true}, false},
		{"the source leads", observe(source, nil), map[uint64]bool{peer: true}, false},
		{"the leader verified it", observe(leader, nil), map[uint64]bool{peer: true, leader: true}, false},
		{"only another follower verified it", observe(leader, nil), map[uint64]bool{peer: true}, true},
		{"the leader is listed as not verified", observe(leader, nil), map[uint64]bool{peer: true, leader: false}, true},
		{"no leader is observed", observe(0, errors.New("no known leader")), map[uint64]bool{peer: true, leader: true}, true},
		{"the observed leader has no identity", observe(0, nil), map[uint64]bool{peer: true, leader: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.store.requireLeaderVerifiedPublication(t.Context(), source, tc.verified)
			if !tc.refused {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrMaterialManifestNoMajority) {
				t.Fatalf("refusal %v is not ErrMaterialManifestNoMajority", err)
			}
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := observe(0, context.Canceled).requireLeaderVerifiedPublication(ctx, source, map[uint64]bool{peer: true})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrMaterialManifestNoMajority) {
		t.Fatalf("cancelled caller got %v, want its own context.Canceled", err)
	}
}
