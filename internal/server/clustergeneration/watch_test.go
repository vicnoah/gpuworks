package clustergeneration

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

const cluster = "0123456789abcdef0123456789abcdef"

// Only a higher generation of the same cluster supersedes, only after the
// database's generation is read, and a verdict stands whatever comes after.
func TestObserveLatchesOnlyAHigherGenerationOfTheSameCluster(t *testing.T) {
	var told []Supersession
	w := New(cluster, 3, func(s Supersession) { told = append(told, s) })
	if w.Observe("a", cluster, 9) {
		t.Fatal("compared before the database's generation was read")
	}
	w.NoteStored(5)
	if got := w.Generation(); got != 5 {
		t.Fatalf("generation = %d, want the higher of identity 3 and database 5", got)
	}
	for _, c := range []struct {
		cluster    string
		generation uint64
	}{{cluster, 5}, {cluster, 4}, {cluster, 0}, {"fedcba9876543210fedcba9876543210", 99}} {
		if w.Observe("a", c.cluster, c.generation) || w.Err() != nil {
			t.Fatalf("%s generation %d superseded generation 5", c.cluster, c.generation)
		}
	}
	if !w.Observe("member-b", cluster, 6) {
		t.Fatal("a higher generation of the same cluster did not supersede")
	}
	err := w.Err()
	var superseded *SupersededError
	if !errors.Is(err, ErrSuperseded) || !errors.As(err, &superseded) {
		t.Fatalf("Err() = %v", err)
	}
	if superseded.Generation != 5 || superseded.SupersedingGeneration != 6 || superseded.Peer != "member-b" || superseded.ClusterID != cluster {
		t.Fatalf("verdict = %+v", superseded.Supersession)
	}
	if w.Observe("member-c", cluster, 9) || w.Observe("member-c", cluster, 1) {
		t.Fatal("a second verdict replaced the first")
	}
	if got := w.Err().(*SupersededError); got.SupersedingGeneration != 6 || got.Peer != "member-b" {
		t.Fatalf("the verdict changed to %+v", got.Supersession)
	}
	if len(told) != 1 {
		t.Fatalf("told %d times, want once", len(told))
	}
	pe := superseded.ProductError()
	if params := pe.Params(); pe.Code() != messages.ErrorClusterDataSuperseded || params["generation"] != "5" || params["superseding_generation"] != "6" || params["peer"] != "member-b" || len(params) != 3 {
		t.Fatalf("product error = %+v", pe)
	}
}

// A member's identity alone sets its generation until the database answers.
func TestGenerationBeforeTheDatabaseIsRead(t *testing.T) {
	w := New(cluster, 7, nil)
	if w.Generation() != 7 || w.StoredRead() || w.Settled() || w.Err() != nil {
		t.Fatalf("generation %d read %v settled %v err %v", w.Generation(), w.StoredRead(), w.Settled(), w.Err())
	}
	w.NoteStored(2)
	if w.Generation() != 7 || !w.StoredRead() {
		t.Fatalf("a lower database generation lowered the member's: %d", w.Generation())
	}
}

// A round asks every peer at once with this member's generation, each
// within the timeout; answers that fail count for nothing; a round in
// progress is joined, not doubled; and a late answer still counts.
func TestRoundAsksEveryPeerOnceAtATime(t *testing.T) {
	w := New(cluster, 0, nil)
	w.NoteStored(4)
	w.timeout = 50 * time.Millisecond
	release := make(chan struct{})
	var calls atomic.Int32
	var mu sync.Mutex
	asked := map[string]uint64{}
	ask := func(ctx context.Context, peer Peer, mine uint64) (Answer, error) {
		calls.Add(1)
		mu.Lock()
		asked[peer.Name] = mine
		mu.Unlock()
		switch peer.Name {
		case "silent":
			<-ctx.Done()
			return Answer{}, ctx.Err()
		case "refuses":
			return Answer{}, errors.New("404")
		case "late":
			<-release
			return Answer{ClusterID: cluster, Generation: 8}, nil
		}
		return Answer{ClusterID: cluster, Generation: 4}, nil
	}
	peers := []Peer{{Name: "same"}, {Name: "silent"}, {Name: "refuses"}, {Name: "late"}}
	ctx, cancel := context.WithCancel(t.Context())
	first := w.Round(ctx, peers, ask)
	second := w.Round(ctx, peers, ask)
	if first != second {
		t.Fatal("a second round started beside the first")
	}
	// The caller's context ending does not end the round.
	cancel()
	select {
	case <-first:
		t.Fatal("the round ended before its slowest answer")
	case <-time.After(100 * time.Millisecond):
	}
	if w.Settled() {
		t.Fatal("settled before the round finished")
	}
	close(release)
	<-first
	if !w.Settled() || calls.Load() != 4 {
		t.Fatalf("settled %v after %d questions, want 4", w.Settled(), calls.Load())
	}
	for name, mine := range asked {
		if mine != 4 {
			t.Fatalf("%s was told generation %d, want 4", name, mine)
		}
	}
	var superseded *SupersededError
	if err := w.Err(); !errors.As(err, &superseded) || superseded.Peer != "late" || superseded.SupersedingGeneration != 8 {
		t.Fatalf("Err() = %v, want superseded by the late answer", err)
	}
	// A round after the verdict runs and changes nothing.
	<-w.Round(t.Context(), []Peer{{Name: "same"}}, ask)
	if w.Err().(*SupersededError).Peer != "late" {
		t.Fatal("a later round replaced the verdict")
	}
}

// A round with no peer finishes and settles at once.
func TestRoundWithoutPeersSettles(t *testing.T) {
	w := New(cluster, 0, nil)
	<-w.Round(t.Context(), nil, func(context.Context, Peer, uint64) (Answer, error) {
		t.Fatal("asked without a peer")
		return Answer{}, nil
	})
	if !w.Settled() || w.Err() != nil {
		t.Fatalf("settled %v err %v", w.Settled(), w.Err())
	}
}
