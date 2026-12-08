package planning

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// portRefused is a failed attempt whose launch was refused for a taken host
// port, as the store records it.
func portRefused(row store.Instance) store.Instance {
	raw, _ := json.Marshal(proto.RuntimeFailure{Code: proto.ErrorEnginePortRefused, Phase: proto.PhaseContainerPrepare})
	row.RuntimeFailure = string(raw)
	return row
}

// A unit's failures are recoverable until its retry budget is spent: three
// charged failures give it up, port refusals are not charged, and a failure
// a later launch replaced is not recoverable whatever the budget.
//
//	go test ./internal/server/planning -run TestRecoverableStopsWhenTheRetryBudgetIsSpent
func TestRecoverableStopsWhenTheRetryBudgetIsSpent(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 1, 10, m, 0, 0, time.UTC) }
	const key = "|[]"
	a := recoveryRow("a", key, proto.InstFailed, at(0), at(1))
	b := recoveryRow("b", key, proto.InstFailed, at(2), at(3))
	c := recoveryRow("c", key, proto.InstFailed, at(4), at(5))
	cases := []struct {
		name     string
		attempts []store.Instance
		others   []store.Instance
		max      int
		spent    bool
		want     []string
	}{
		{name: "one failure", attempts: []store.Instance{a}, max: UnitAttempts, want: []string{"a"}},
		{name: "two failures, the second the retry of the first", attempts: []store.Instance{a, b}, max: UnitAttempts, want: []string{"b"}},
		{name: "three failures spend the budget", attempts: []store.Instance{a, b, c}, max: UnitAttempts, spent: true, want: []string{}},
		{name: "a lower budget is spent sooner", attempts: []store.Instance{a, b}, max: 2, spent: true, want: []string{}},
		{name: "port refusals are not charged", attempts: []store.Instance{portRefused(a), portRefused(b), c}, max: UnitAttempts, want: []string{"c"}},
		{name: "a replaced failure is not recoverable",
			attempts: []store.Instance{a}, others: []store.Instance{recoveryRow("r", key, proto.InstRunning, at(2), at(2))},
			max: UnitAttempts, want: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			insts := append(append([]store.Instance(nil), tc.attempts...), tc.others...)
			if exhausted := AttemptsExhausted(tc.attempts, tc.max); exhausted != tc.spent {
				t.Fatalf("exhausted = %v, want %v", exhausted, tc.spent)
			}
			got := uuidsOfRows(Recoverable(key, tc.attempts, insts, tc.max))
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("recoverable = %v, want %v", got, tc.want)
			}
		})
	}
}

// recoverableDeployment is an active pool deployment of replicas over nodes.
func recoverableDeployment(id uint, replicas int, nodes ...uint) *store.Deployment {
	raw, _ := json.Marshal(nodes)
	return &store.Deployment{ID: id, Name: fmt.Sprint("dep-", id), NodeID: nodes[0], NodeIDs: string(raw), Replicas: replicas, State: store.DeployActive}
}

// poolKey is the unit key of dep's pool replicas.
func poolKey(dep *store.Deployment) string {
	return DeploymentUnits(dep, nil, nil)[0].Key()
}

// placed is row on node of dep.
func placed(row store.Instance, dep *store.Deployment, node uint) store.Instance {
	row.DeploymentID, row.NodeID = dep.ID, node
	return row
}

// A deployment's failures are recoverable as its next reconcile pass finds
// them: while it is active, still has the replica, has budget left and no
// launch replaced them; a failure a scale-down left behind, one of a unit
// the placement no longer has, a stopped deployment and an unreadable
// placement recover nothing.
//
//	go test ./internal/server/planning -run TestRecoverableAttemptsAreThoseTheNextPassRecovers
func TestRecoverableAttemptsAreThoseTheNextPassRecovers(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 1, 10, m, 0, 0, time.UTC) }
	uuids := map[uint]string{1: "node-1", 2: "node-2"}
	one := recoverableDeployment(1, 1, 1)
	key := poolKey(one)
	failed := placed(recoveryRow("f", key, proto.InstFailed, at(0), at(5)), one, 1)
	running := placed(recoveryRow("r", key, proto.InstRunning, at(0), at(0)), one, 2)
	cases := []struct {
		name  string
		dep   func() *store.Deployment
		insts []store.Instance
		want  []string
	}{
		{name: "its only replica failed", dep: func() *store.Deployment { return one }, insts: []store.Instance{failed}, want: []string{"f"}},
		{name: "two replicas, one failed", dep: func() *store.Deployment { return recoverableDeployment(1, 2, 1, 2) },
			insts: []store.Instance{failed, running}, want: []string{"f"}},
		{name: "a scale-down took the failed replica", dep: func() *store.Deployment { return recoverableDeployment(1, 1, 1, 2) },
			insts: []store.Instance{failed, running}, want: []string{}},
		{name: "recovered", dep: func() *store.Deployment { return one },
			insts: []store.Instance{failed, placed(recoveryRow("again", key, proto.InstRunning, at(6), at(6)), one, 1)}, want: []string{}},
		{name: "a unit the placement no longer has", dep: func() *store.Deployment { return one },
			insts: []store.Instance{placed(recoveryRow("stale", "prefill|[]", proto.InstFailed, at(0), at(5)), one, 1)}, want: []string{}},
		{name: "stopped", dep: func() *store.Deployment { d := *one; d.State = store.DeployStopped; return &d },
			insts: []store.Instance{failed}, want: []string{}},
		{name: "an unreadable placement", dep: func() *store.Deployment { d := *one; d.Placement = `{"pd": 3}`; return &d },
			insts: []store.Instance{failed}, want: []string{}},
		{name: "the budget spent", dep: func() *store.Deployment { return one },
			insts: []store.Instance{
				placed(recoveryRow("f1", key, proto.InstFailed, at(0), at(1)), one, 1),
				placed(recoveryRow("f2", key, proto.InstFailed, at(2), at(3)), one, 1),
				placed(recoveryRow("f3", key, proto.InstFailed, at(4), at(5)), one, 1)},
			want: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := uuidsOfRows(RecoverableAttempts(tc.dep(), tc.insts, uuids, UnitAttempts))
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("recoverable = %v, want %v", got, tc.want)
			}
		})
	}
}

// Each recoverable failure counts on the node it failed on, with each
// deployment matched over the nodes it lists; an attempt placed on no node
// counts nowhere. The replicas of a pool share one retry budget.
func TestRecoverableByNodeCountsEachFailureWhereItFailed(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 1, 10, m, 0, 0, time.UTC) }
	a := recoverableDeployment(1, 1, 1)
	b := recoverableDeployment(2, 3, 2, 3)
	rows := store.RecoveryRows{
		Deployments: []store.Deployment{*a, *b},
		Instances: []store.Instance{
			placed(recoveryRow("a-failed", poolKey(a), proto.InstFailed, at(0), at(5)), a, 1),
			placed(recoveryRow("b-failed-2", poolKey(b), proto.InstFailed, at(0), at(5)), b, 2),
			placed(recoveryRow("b-failed-3", poolKey(b), proto.InstFailed, at(0), at(6)), b, 3),
			// A launch refused for a port before it was placed: not charged,
			// so the key's budget is not spent.
			placed(portRefused(recoveryRow("b-unplaced", poolKey(b), proto.InstFailed, at(0), at(7))), b, 0),
		},
		NodeUUIDs: map[uint]string{1: "node-1", 2: "node-2", 3: "node-3"},
	}
	got := RecoverableByNode(rows, UnitAttempts)
	if len(got) != 3 || got[1] != 1 || got[2] != 1 || got[3] != 1 {
		t.Fatalf("recoverable by node = %v", got)
	}
	if got := RecoverableByNode(store.RecoveryRows{}, UnitAttempts); len(got) != 0 {
		t.Fatalf("no rows = %v", got)
	}
}

// The store reads the work of the fleet with the recovery rule over the rows
// it selects by typed columns (store.RecoveryRows): the active deployments
// with a failed leader. That selection must lose nothing the rule would find
// over every deployment and instance of the store, so the counts
// NodeFleetWork reports are the rule's over the whole store, on a fleet of
// random histories: pool and listed replicas, crashes, retries, recoveries,
// port refusals, scale-downs, followers and stopped deployments.
//
//	go test ./internal/server/planning -run TestTheFleetReadLosesNoRecoverableAttempt -v
func TestTheFleetReadLosesNoRecoverableAttempt(t *testing.T) {
	st := foreignStore(t)
	rng := rand.New(rand.NewPCG(20261202, 1))
	var nodes []*store.Node
	for i := range 12 {
		node, _, err := st.CreateNodePending(fmt.Sprintf("recoverable-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, node)
	}
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seq := 0
	for d := range 40 {
		replicas := 1 + rng.IntN(3)
		listed := []uint{nodes[rng.IntN(len(nodes))].ID, nodes[rng.IntN(len(nodes))].ID}
		raw, _ := json.Marshal(listed)
		state := store.DeployActive
		if rng.IntN(6) == 0 {
			state = store.DeployStopped
		}
		dep, err := createDeployment(st, &store.Deployment{Name: fmt.Sprint("recoverable-", d), NodeID: listed[0], NodeIDs: string(raw), Replicas: replicas, State: state})
		if err != nil {
			t.Fatal(err)
		}
		key := poolKey(dep)
		if rng.IntN(5) == 0 {
			key = "|[1]" // a unit this placement does not have
		}
		for range rng.IntN(7) {
			seq++
			created := base.Add(time.Duration(seq) * time.Minute)
			inst := &store.Instance{UUID: fmt.Sprint("inst-", seq), DeploymentID: dep.ID, NodeID: nodes[rng.IntN(len(nodes))].ID,
				CreatedAt: created, UpdatedAt: created,
				ScheduleExpl: NewScheduleRecord(LaunchPlan{}, false, nil, &UnitRecord{Key: key}).Encode()}
			switch rng.IntN(6) {
			case 0, 1, 2:
				inst.State = proto.InstFailed
				failed := created.Add(time.Duration(rng.IntN(90)) * time.Second)
				inst.FailedAt, inst.UpdatedAt = &failed, failed
				if rng.IntN(4) == 0 {
					*inst = portRefused(*inst)
				}
			case 3:
				inst.State = proto.InstRunning
			case 4:
				inst.State = proto.InstStarting
			default:
				inst.State = proto.InstRemoving
			}
			inst.Headless = rng.IntN(8) == 0
			if _, err := st.CreateInstance(inst); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, attempts := range []int{1, 2, UnitAttempts} {
		// The rule over every deployment and instance of the store, each
		// deployment over the nodes it lists, as the controller reads them.
		deps, err := st.ListDeployments()
		if err != nil {
			t.Fatal(err)
		}
		want := map[uint]int{}
		total := 0
		for i := range deps {
			insts, err := st.InstancesForDeployment(deps[i].ID)
			if err != nil {
				t.Fatal(err)
			}
			uuids := map[uint]string{}
			for _, id := range deps[i].NodeIDList() {
				if node, err := st.NodeByID(id); err == nil {
					uuids[node.ID] = node.UUID
				}
			}
			for _, inst := range RecoverableAttempts(&deps[i], insts, uuids, attempts) {
				want[inst.NodeID]++
				total++
			}
		}
		budget := attempts
		recovery := store.NewRecoveryCounts(store.RecoveryRule{Count: RecoverableByNode, Attempts: func() int { return budget }}, time.Hour)
		fleet, err := st.NodeFleetWork(context.Background(), recovery)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range fleet {
			if w.RecoverableInstances != want[w.ID] {
				t.Fatalf("budget %d: node %d reads %d recoverable, the rule over the store says %d", attempts, w.ID, w.RecoverableInstances, want[w.ID])
			}
		}
		t.Logf("budget %d: %d recoverable attempts", attempts, total)
		if attempts == UnitAttempts && total == 0 {
			t.Fatal("the fleet has no recoverable attempt: the comparison proves nothing")
		}
	}
}
