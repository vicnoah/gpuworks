package benchqueue

import (
	"math/rand/v2"
	"reflect"
	"testing"
)

func active(id uint, origin string, deployment, node uint) Run {
	return Run{ID: id, Name: "run", LoadOrigin: origin, DeploymentID: deployment, TargetNodeID: node}
}

func queued(id uint, origin string, deployment, node uint) Run {
	r := active(id, origin, deployment, node)
	r.Queued = true
	return r
}

func TestQueuedRunsStartFirstComeFirstServedAmongConflictingRuns(t *testing.T) {
	for name, tc := range map[string]struct {
		runs  []Run
		admit []uint
	}{
		"nothing active: the oldest of two conflicting queued runs goes first": {
			runs:  []Run{queued(7, "node:1", 0, 0), queued(5, "node:1", 0, 0)},
			admit: []uint{5},
		},
		"runs that conflict with nobody start together": {
			runs:  []Run{queued(5, "node:1", 10, 100), queued(6, "node:2", 11, 101), queued(7, "server", 0, 0)},
			admit: []uint{5, 6, 7},
		},
		"a running run holds back every kind of overlap": {
			runs: []Run{
				active(1, "node:1", 10, 100),
				queued(2, "node:1", 0, 0),    // same origin
				queued(3, "node:2", 10, 100), // same deployment
				queued(4, "node:3", 11, 100), // same node
				queued(5, "node:4", 12, 102),
			},
			admit: []uint{5},
		},
		"an older queued run waiting itself still holds back a later one": {
			// 3 waits on 1 (origin); 4 does not overlap 1 but shares a
			// deployment with 3, so it waits behind 3 rather than jumping it.
			runs:  []Run{active(1, "node:1", 0, 0), queued(3, "node:1", 10, 100), queued(4, "node:2", 10, 100)},
			admit: nil,
		},
		"a later run does not hold back an older one": {
			runs:  []Run{queued(3, "node:1", 10, 100), queued(4, "node:1", 10, 100)},
			admit: []uint{3},
		},
		"external targets overlap only by origin": {
			runs:  []Run{active(1, "node:1", 0, 0), queued(2, "node:2", 0, 0), queued(3, "node:2", 0, 0)},
			admit: []uint{2},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Evaluate(tc.runs).Admissible(tc.runs); !reflect.DeepEqual(got, tc.admit) {
				t.Fatalf("admissible %v, want %v", got, tc.admit)
			}
		})
	}
}

// The node is whatever the caller resolved now: a deployment whose leader
// moved is judged by the node it is on, not the one it was on at creation.
func TestAMovedLeaderIsJudgedByItsCurrentNode(t *testing.T) {
	before := []Run{active(1, "node:1", 10, 100), queued(2, "node:2", 11, 100)}
	if got := Evaluate(before).Admissible(before); got != nil {
		t.Fatalf("on the measured node: admissible %v", got)
	}
	after := []Run{active(1, "node:1", 10, 100), queued(2, "node:2", 11, 200)}
	if got := Evaluate(after).Admissible(after); !reflect.DeepEqual(got, []uint{2}) {
		t.Fatalf("moved away: admissible %v", got)
	}
}

func TestStandingNamesTheOldestHolderOfEachOverlapOnce(t *testing.T) {
	runs := []Run{
		active(1, "node:1", 10, 100),
		active(2, "node:1", 0, 0),
		active(3, "node:2", 11, 101),
		queued(4, "node:1", 10, 101),
	}
	s, ok := Evaluate(runs).Standing(4)
	want := Standing{Admit: false, Position: 1, Blockers: []Blocker{
		{RunID: 1, RunName: "run", Kind: KindLoadOrigin},
		{RunID: 3, RunName: "run", Kind: KindTargetNode},
	}}
	if !ok || !reflect.DeepEqual(s, want) {
		t.Fatalf("standing %+v, want %+v", s, want)
	}
	if _, ok := Evaluate(runs).Standing(1); ok {
		t.Fatal("a running run has no standing")
	}
}

func TestPlaceIsTheStandingOfARunNewerThanAllOthers(t *testing.T) {
	runs := []Run{active(1, "server", 0, 0), queued(2, "server", 0, 0), queued(3, "node:1", 10, 100)}
	q := Evaluate(runs)
	if s := q.Place(Run{ID: 9, LoadOrigin: "node:2", DeploymentID: 20, TargetNodeID: 200}); !s.Admit || s.Position != 1 || s.Blockers != nil {
		t.Fatalf("free run: %+v", s)
	}
	s := q.Place(Run{ID: 9, LoadOrigin: "server", DeploymentID: 10, TargetNodeID: 100})
	if s.Admit || s.Position != 3 {
		t.Fatalf("behind 2 (origin) and 3 (deployment): %+v", s)
	}
}

// Position counts the conflicting older queued runs; the per-key counts must
// agree with comparing every pair, including runs that share several keys.
func TestPositionAgreesWithPairwiseCounting(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for round := range 200 {
		var runs []Run
		for id := uint(1); id <= 40; id++ {
			r := Run{ID: id, Queued: rng.IntN(3) > 0, LoadOrigin: []string{"server", "node:1", "node:2", "node:3"}[rng.IntN(4)]}
			if rng.IntN(4) > 0 {
				r.DeploymentID = uint(1 + rng.IntN(4))
				r.TargetNodeID = uint(1 + rng.IntN(3))
			}
			runs = append(runs, r)
		}
		rng.Shuffle(len(runs), func(i, j int) { runs[i], runs[j] = runs[j], runs[i] })
		q := Evaluate(runs)
		for _, r := range runs {
			if !r.Queued {
				continue
			}
			ahead, blocked := 0, false
			for _, o := range runs {
				if o.ID == r.ID || Conflict(r, o) == "" {
					continue
				}
				if !o.Queued || o.ID < r.ID {
					blocked = true
				}
				if o.Queued && o.ID < r.ID {
					ahead++
				}
			}
			s, _ := q.Standing(r.ID)
			if s.Position != ahead+1 || s.Admit == blocked {
				t.Fatalf("round %d run %d: standing %+v, pairwise ahead=%d blocked=%v", round, r.ID, s, ahead, blocked)
			}
		}
	}
}
