package batch

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// slowCommitRepo is a repo whose progress commit takes commit to land, as a
// database the leader is cut off from does; a commit whose context ends
// first is abandoned and not written.
type slowCommitRepo struct {
	*memRepo
	commit time.Duration

	mu        sync.Mutex
	abandoned int
}

func (s *slowCommitRepo) SaveProgress(ctx context.Context, id string, p Progress) error {
	select {
	case <-time.After(s.commit):
		return s.memRepo.SaveProgress(ctx, id, p)
	case <-ctx.Done():
		s.mu.Lock()
		s.abandoned++
		s.mu.Unlock()
		return ctx.Err()
	}
}

func (s *slowCommitRepo) abandonedCommits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.abandoned
}

// When the term ends, the last checkpoint gets FinalCheckpoint and no more: a
// commit that takes longer is abandoned and the run returns at once.
func TestFinalCheckpointIsAbandonedAfterItsDeadline(t *testing.T) {
	inFlight := make(chan struct{})
	r := newRig(t, Config{PerBatch: 1, FinalCheckpoint: 50 * time.Millisecond}, func(ctx context.Context, _ Owner, _ string, body []byte) Reply {
		if strings.Contains(string(body), `"q0"`) {
			return okReply(`{"ok":true}`)
		}
		// One slot: q1 is sent only after q0's result is in the partial file.
		close(inFlight)
		<-ctx.Done()
		return Reply{Err: ctx.Err()}
	})
	slow := &slowCommitRepo{memRepo: r.repo, commit: 300 * time.Millisecond}
	r.svc = New(slow, r.send, r.cfg)
	stop := r.start()
	b := r.batchOf(2)
	select {
	case <-inFlight:
	case <-time.After(10 * time.Second):
		t.Fatal("the second request was never sent")
	}

	began := time.Now()
	stop()
	took := time.Since(began)

	if n := slow.abandonedCommits(); n != 1 {
		t.Fatalf("abandoned commits = %d, want the final checkpoint abandoned once", n)
	}
	if took >= time.Second {
		t.Fatalf("the run returned %v after its term ended, want well under 3s", took)
	}
	if n := r.repo.saveCount(); n != 0 {
		t.Fatalf("progress saves = %d, want none past the deadline", n)
	}
	if got, _ := r.repo.GetBatch(0, b.ID); got.Completed != 0 {
		t.Fatalf("batch after the abandoned checkpoint = %+v", got)
	}
}

func TestFinalCheckpointDefaultsToThreeSeconds(t *testing.T) {
	if got := (Config{}).withDefaults().FinalCheckpoint; got != 3*time.Second {
		t.Fatalf("default FinalCheckpoint = %v, want 3s", got)
	}
}
