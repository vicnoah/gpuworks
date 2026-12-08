package planning

import (
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// recoveryRow is a leader launched for key at created; a failed one failed
// at updated, its row last written then too.
func recoveryRow(uuid, key, state string, created, updated time.Time) store.Instance {
	row := store.Instance{UUID: uuid, State: state, CreatedAt: created, UpdatedAt: updated,
		ScheduleExpl: NewScheduleRecord(LaunchPlan{}, false, nil, &UnitRecord{Key: key}).Encode()}
	if state == proto.InstFailed {
		failed := updated
		row.FailedAt = &failed
	}
	return row
}

func uuidsOfRows(rows []store.Instance) []string {
	out := []string{}
	for _, row := range rows {
		out = append(out, row.UUID)
	}
	return out
}

// Which failures are still to be recovered is derived from the rows alone:
// a launch after a failure replaces it, a retry that failed in turn is the
// next failure, and a replica that kept running while another failed
// replaces nothing.
func TestUnrecoveredFollowsLaunchesAfterEachFailure(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 1, 10, m, 0, 0, time.UTC) }
	const key = "|[]"
	cases := []struct {
		name     string
		attempts []store.Instance
		others   []store.Instance
		want     []string
	}{
		{name: "nothing failed", want: []string{}},
		{name: "a crash not yet recovered",
			attempts: []store.Instance{recoveryRow("a", key, proto.InstFailed, at(0), at(5))},
			want:     []string{"a"}},
		{name: "a crash recovered",
			attempts: []store.Instance{recoveryRow("a", key, proto.InstFailed, at(0), at(5))},
			others:   []store.Instance{recoveryRow("r", key, proto.InstRunning, at(6), at(6))},
			want:     []string{}},
		{name: "a retry that failed too",
			attempts: []store.Instance{recoveryRow("a", key, proto.InstFailed, at(0), at(5)), recoveryRow("b", key, proto.InstFailed, at(6), at(8))},
			want:     []string{"b"}},
		{name: "a replica running since before the crash replaces nothing",
			attempts: []store.Instance{recoveryRow("a", key, proto.InstFailed, at(0), at(5))},
			others:   []store.Instance{recoveryRow("x", key, proto.InstRunning, at(1), at(2))},
			want:     []string{"a"}},
		{name: "two failures at once, one relaunched",
			attempts: []store.Instance{recoveryRow("a", key, proto.InstFailed, at(0), at(5)), recoveryRow("b", key, proto.InstFailed, at(0), at(5).Add(time.Second))},
			others:   []store.Instance{recoveryRow("r", key, proto.InstStarting, at(7), at(7))},
			want:     []string{"b"}},
		{name: "a launch of another unit replaces nothing",
			attempts: []store.Instance{recoveryRow("a", key, proto.InstFailed, at(0), at(5))},
			others:   []store.Instance{recoveryRow("o", "decode|n[]", proto.InstRunning, at(7), at(7))},
			want:     []string{"a"}},
		{name: "a failed row written after its replacement started stays recovered",
			attempts: []store.Instance{func() store.Instance {
				a := recoveryRow("a", key, proto.InstFailed, at(0), at(5))
				a.UpdatedAt = at(9) // the end of a failed sleep's claim, after r started
				return a
			}()},
			others: []store.Instance{recoveryRow("r", key, proto.InstRunning, at(6), at(6))},
			want:   []string{}},
		{name: "a row that failed before its failure time was recorded reads its last update",
			attempts: []store.Instance{func() store.Instance {
				a := recoveryRow("a", key, proto.InstFailed, at(0), at(7))
				a.FailedAt = nil
				return a
			}()},
			others: []store.Instance{recoveryRow("r", key, proto.InstRunning, at(6), at(6))},
			want:   []string{"a"}},
		{name: "a failed row that is no attempt of the key any more replaces nothing",
			attempts: []store.Instance{recoveryRow("a", key, proto.InstFailed, at(0), at(5))},
			others:   []store.Instance{recoveryRow("left", key, proto.InstFailed, at(6), at(8))},
			want:     []string{"a"}},
		{name: "a follower is not a launch",
			attempts: []store.Instance{recoveryRow("a", key, proto.InstFailed, at(0), at(5))},
			others: []store.Instance{func() store.Instance {
				f := recoveryRow("f", key, proto.InstRunning, at(7), at(7))
				f.Headless = true
				return f
			}()},
			want: []string{"a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			insts := append(append([]store.Instance(nil), tc.attempts...), tc.others...)
			got := uuidsOfRows(Unrecovered(key, tc.attempts, insts))
			if len(got) != len(tc.want) {
				t.Fatalf("unrecovered = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("unrecovered = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// A key keeps no more unrecovered failures than it has replicas waiting for
// an instance; the oldest beyond that, and the failures only they replaced,
// are left behind by the scale-down that took their replicas.
//
//	go test ./internal/server/planning -run TestLeftAttemptsAreTheFailuresAScaleDownTookTheReplicasOf
func TestLeftAttemptsAreTheFailuresAScaleDownTookTheReplicasOf(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 1, 10, m, 0, 0, time.UTC) }
	const key = "|[]"
	unit := Unit{Ranks: []UnitRank{{}}}
	slots := func(filled []store.Instance, waiting int) []UnitSlot {
		var out []UnitSlot
		for i := range filled {
			out = append(out, UnitSlot{Unit: unit, Key: key, Inst: &filled[i]})
		}
		for range waiting {
			out = append(out, UnitSlot{Unit: unit, Key: key})
		}
		return out
	}
	running := recoveryRow("a", key, proto.InstRunning, at(0), at(0))
	cases := []struct {
		name     string
		failed   []store.Instance
		others   []store.Instance
		filled   []store.Instance
		waiting  int
		wantLeft []string
	}{
		{name: "a failure whose replica waits stays",
			failed: []store.Instance{recoveryRow("b", key, proto.InstFailed, at(0), at(5))},
			filled: []store.Instance{running}, waiting: 1, wantLeft: []string{}},
		{name: "a failure whose replica a scale-down took is left",
			failed: []store.Instance{recoveryRow("b", key, proto.InstFailed, at(0), at(5))},
			filled: []store.Instance{running}, wantLeft: []string{"b"}},
		{name: "a recovered failure stays a spent attempt",
			failed: []store.Instance{recoveryRow("b", key, proto.InstFailed, at(0), at(5))},
			others: []store.Instance{recoveryRow("r", key, proto.InstRunning, at(6), at(6))},
			filled: []store.Instance{running, recoveryRow("r", key, proto.InstRunning, at(6), at(6))}, wantLeft: []string{}},
		{name: "of two failures with one replica waiting the older is left",
			failed: []store.Instance{recoveryRow("b", key, proto.InstFailed, at(0), at(5)), recoveryRow("c", key, proto.InstFailed, at(0), at(7))},
			filled: []store.Instance{running}, waiting: 1, wantLeft: []string{"b"}},
		{name: "a left failure takes the failure only it replaced with it",
			failed: []store.Instance{recoveryRow("b", key, proto.InstFailed, at(0), at(5)), recoveryRow("b2", key, proto.InstFailed, at(6), at(8))},
			filled: []store.Instance{running}, wantLeft: []string{"b2", "b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			insts := append(append(append([]store.Instance(nil), tc.failed...), tc.others...), running)
			match := UnitMatch{Slots: slots(tc.filled, tc.waiting), Failed: map[string][]store.Instance{}}
			if len(tc.failed) > 0 {
				match.Failed[key] = tc.failed
			}
			left := LeftAttempts(match, insts)
			got := uuidsOfRows(left)
			if len(got) != len(tc.wantLeft) {
				t.Fatalf("left = %v, want %v", got, tc.wantLeft)
			}
			for i := range got {
				if got[i] != tc.wantLeft[i] {
					t.Fatalf("left = %v, want %v", got, tc.wantLeft)
				}
			}
			kept := match.WithoutAttempts(left)
			if len(kept.Failed[key])+len(left) != len(tc.failed) || len(match.Failed[key]) != len(tc.failed) {
				t.Fatalf("kept %d attempts and left %d of %d; the match given changed to %d", len(kept.Failed[key]), len(left), len(tc.failed), len(match.Failed[key]))
			}
			if unrecovered := Unrecovered(key, kept.Failed[key], insts); len(unrecovered) > tc.waiting {
				t.Fatalf("still unrecovered %v with %d replicas waiting", uuidsOfRows(unrecovered), tc.waiting)
			}
		})
	}
}
