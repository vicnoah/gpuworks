package app

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/cardhealth"
	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// slowEpisodes is an episode store whose writes take commit to finish, as a
// commit on slow storage does, and give up when their context ends. pruned is
// told when the term's start (its reload and first prune) is over.
type slowEpisodes struct {
	commit  time.Duration
	pruned  chan struct{}
	resume  chan struct{}
	written atomic.Int32
	gaveUp  atomic.Int32
}

func (s *slowEpisodes) OpenEpisodes() ([]cardhealth.Episode, error) { return nil, nil }

func (s *slowEpisodes) DeleteEpisodesEndedBefore(time.Time, int) (int, error) {
	close(s.pruned)
	<-s.resume
	return 0, nil
}

func (s *slowEpisodes) SaveEpisodes(ctx context.Context, eps []*cardhealth.Episode) error {
	select {
	case <-time.After(s.commit):
		s.written.Add(int32(len(eps)))
		return nil
	case <-ctx.Done():
		s.gaveUp.Add(1)
		return ctx.Err()
	}
}

// The card records' last write when a term ends is bounded by the tier's
// final-write limit. On slow-storage one commit may take as long as a
// routine renewal there (the membership grant timeout, S), so a write that
// takes 4 s is allowed to finish; on standard the limit stays 3 s and the
// same write is given up.
func TestTheLastCardRecordWriteIsBoundedByTheTier(t *testing.T) {
	previous := cluster.ProcessStorageTier()
	t.Cleanup(func() { cluster.UseStorageTier(previous) })
	if got := termFinalWriteFor(storagetier.SlowStorage); got < store.ClusterMembershipGrantTimeout {
		t.Fatalf("slow-storage final-write limit = %v, shorter than S = %v", got, store.ClusterMembershipGrantTimeout)
	}
	for _, tc := range []struct {
		tier     storagetier.Tier
		finishes bool
	}{{storagetier.SlowStorage, true}, {storagetier.Standard, false}} {
		t.Run(string(tc.tier), func(t *testing.T) {
			cluster.UseStorageTier(tc.tier)
			st := &slowEpisodes{commit: 4 * time.Second, pruned: make(chan struct{}), resume: make(chan struct{})}
			c := &cardHealth{Tracker: cardhealth.New(slog.New(slog.NewTextHandler(io.Discard, nil)), st), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			ctx, endTerm := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); c.run(ctx) }()
			<-st.pruned // the term began: its reload is over
			check := proto.CardCheck{ID: accelerator.CheckVendorHealth, Status: proto.CheckFail, Code: accelerator.HealthMemoryUncorrectable}
			c.Observe("node-1", 7, time.Now(), []proto.GPUInfo{{Index: 0, UUID: "GPU-final", Vendor: "nvidia", Checks: []proto.CardCheck{check}}})
			endTerm()
			close(st.resume)
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("the term did not end")
			}
			if finished := st.written.Load() == 1 && st.gaveUp.Load() == 0; finished != tc.finishes {
				t.Fatalf("%s: a 4 s final write finished = %v (written %d, given up %d), want %v",
					tc.tier, finished, st.written.Load(), st.gaveUp.Load(), tc.finishes)
			}
		})
	}
}

// The final-write limit on each tier: standard's 3 s, at least S on
// slow-storage, and stretched with a slower latency.
func TestTermFinalWriteForEachTier(t *testing.T) {
	for _, tc := range []struct {
		tier storagetier.Tier
		want time.Duration
	}{
		{storagetier.Standard, 3 * time.Second},
		{storagetier.SlowStorage, store.ClusterMembershipGrantTimeout},
		{"slow-storage@100ms", 6 * time.Second},
	} {
		if got := termFinalWriteFor(tc.tier); got != tc.want {
			t.Errorf("%s: final-write limit = %v, want %v", tc.tier, got, tc.want)
		}
	}
}
