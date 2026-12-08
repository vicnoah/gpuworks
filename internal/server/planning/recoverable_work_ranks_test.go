package planning

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// twoNodeDeployment is an active one-replica deployment over two nodes: its
// leader rank on lead, its follower rank on follow.
func twoNodeDeployment(id, lead, follow uint) *store.Deployment {
	raw, _ := json.Marshal([]uint{lead, follow})
	return &store.Deployment{ID: id, Name: fmt.Sprint("dep-", id), NodeID: lead, NodeIDs: string(raw), Replicas: 1, NNodes: 2, DistGroup: fmt.Sprint("g-", id),
		Placement: `{"tp":2}`, State: store.DeployActive}
}

// generationRows are a two-node generation of dep's unit: its leader on lead
// in state, launched at created, and its follower on follow, or none when
// follow is 0 (the follower row is removed soon after its leader fails).
func generationRows(dep *store.Deployment, unit Unit, uuid string, attempt int, lead, follow uint, state string, created, updated time.Time) []store.Instance {
	leader := placed(recoveryRow(uuid, unit.Key(), state, created, updated), dep, lead)
	leader.ScheduleExpl = NewScheduleRecord(LaunchPlan{}, false, nil, &UnitRecord{Key: unit.Key(), Followers: unit.FollowersKey()}).Encode()
	leader.NNodes, leader.DistGroup, leader.DistAttempt = 2, dep.DistGroup, attempt
	rows := []store.Instance{leader}
	if follow != 0 {
		f := store.Instance{UUID: uuid + "-f", DeploymentID: dep.ID, NodeID: follow, State: proto.InstRemoving, Headless: true, NodeRank: 1,
			NNodes: 2, DistGroup: dep.DistGroup, DistAttempt: attempt, CreatedAt: created, UpdatedAt: updated}
		if state != proto.InstFailed {
			f.State = state
		}
		rows = append(rows, f)
	}
	return rows
}

// A failed generation of a multi-node replica counts on every node its
// recovery starts a rank on (RecoveryNodes), whatever hold the node
// carries: the leader's node, and the follower's node, whose follower the
// controller withdrew with the failed generation. It counts there whether
// the follower row is still on record or already removed (the rank then
// names only that node), and nowhere once the recovery started or the
// unit's retry budget is spent.
//
//	go test ./internal/server/planning -run TestRecoverableByNodeCountsEveryNodeAFailedGenerationGoesBackTo
func TestRecoverableByNodeCountsEveryNodeAFailedGenerationGoesBackTo(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 3, 10, m, 0, 0, time.UTC) }
	uuids := map[uint]string{1: "lead", 2: "follow", 3: "other"}
	dep := twoNodeDeployment(1, 1, 2)
	units := UnitsOfDeployment(dep, nil, uuids)
	if len(units) != 1 || !units[0].MultiNode() {
		t.Fatalf("units = %+v, want one two-node unit", units)
	}
	unit := units[0]
	cases := []struct {
		name  string
		insts []store.Instance
		max   int
		want  map[uint]int
	}{
		{name: "the leader failed, its follower row still on record",
			insts: generationRows(dep, unit, "g1", 1, 1, 2, proto.InstFailed, at(0), at(5)), max: UnitAttempts, want: map[uint]int{1: 1, 2: 1}},
		{name: "the leader failed, its follower row removed",
			insts: generationRows(dep, unit, "g1", 1, 1, 0, proto.InstFailed, at(0), at(5)), max: UnitAttempts, want: map[uint]int{1: 1, 2: 1}},
		{name: "a follower of another generation on another node is not this one's",
			insts: append(generationRows(dep, unit, "g1", 1, 1, 0, proto.InstFailed, at(0), at(5)),
				store.Instance{UUID: "x-f", DeploymentID: dep.ID, NodeID: 3, State: proto.InstRemoving, Headless: true, NodeRank: 1, NNodes: 2, DistGroup: "g-other", DistAttempt: 1}),
			max: UnitAttempts, want: map[uint]int{1: 1, 2: 1}},
		{name: "recovered: the next generation runs",
			insts: append(generationRows(dep, unit, "g1", 1, 1, 0, proto.InstFailed, at(0), at(5)),
				generationRows(dep, unit, "g2", 2, 1, 2, proto.InstRunning, at(6), at(6))...),
			max: UnitAttempts, want: map[uint]int{}},
		{name: "the retry budget spent",
			insts: append(generationRows(dep, unit, "g1", 1, 1, 0, proto.InstFailed, at(0), at(5)),
				generationRows(dep, unit, "g2", 2, 1, 0, proto.InstFailed, at(6), at(8))...),
			max: 2, want: map[uint]int{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows := store.RecoveryRows{Deployments: []store.Deployment{*dep}, Instances: tc.insts, NodeUUIDs: uuids}
			got := RecoverableByNode(rows, tc.max)
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("recoverable by node = %v, want %v", got, tc.want)
			}
		})
	}
}

// A recovery starts a rank on the node on record for it, or, with none on
// record, on the one node the rank names; a rank with several candidates and
// none on record is not a recovery's to place on a held node. The
// controller's takesUnit and the server's count (RecoveryNodes) both read
// it.
func TestRecoveryRankNode(t *testing.T) {
	ranks := map[int]string{0: "lead", 1: "ran"}
	cases := []struct {
		rank       int
		candidates []string
		want       string
		ok         bool
	}{
		{rank: 1, candidates: []string{"ran"}, want: "ran", ok: true},
		{rank: 1, candidates: []string{"other", "ran"}, want: "ran", ok: true},
		{rank: 2, candidates: []string{"named"}, want: "named", ok: true},
		{rank: 2, candidates: []string{"one", "two"}},
		{rank: 2},
	}
	for _, tc := range cases {
		got, ok := RecoveryRankNode(ranks, tc.rank, tc.candidates)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("rank %d over %v = %q %v, want %q %v", tc.rank, tc.candidates, got, ok, tc.want, tc.ok)
		}
	}
}

// A follower rank that names several nodes and has none on record is not a
// recovery's to put on a held node, so its failure counts only on the
// leader's node; with the follower row on record it counts there too. (A
// placement names one node per multi-node rank today; the rule does not
// depend on it.)
func TestRecoveryNodesOfARankWithSeveralCandidates(t *testing.T) {
	uuids := map[uint]string{1: "lead", 2: "follow", 3: "other"}
	unit := Unit{Ranks: []UnitRank{{Nodes: []string{"lead"}}, {Nodes: []string{"follow", "other"}}}}
	leader := store.Instance{UUID: "l", NodeID: 1, State: proto.InstFailed, DistGroup: "g", DistAttempt: 1}
	if got := RecoveryNodes(unit, leader, []store.Instance{leader}, uuids); fmt.Sprint(got) != "[1]" {
		t.Fatalf("recovery nodes without the follower on record = %v, want [1]", got)
	}
	follower := store.Instance{UUID: "f", NodeID: 3, State: proto.InstRemoving, Headless: true, NodeRank: 1, DistGroup: "g", DistAttempt: 1}
	if got := RecoveryNodes(unit, leader, []store.Instance{leader, follower}, uuids); fmt.Sprint(got) != "[1 3]" {
		t.Fatalf("recovery nodes with the follower on record = %v, want [1 3]", got)
	}
}
