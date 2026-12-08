package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
)

// workInstance places an instance in state (and phase) on node, as the
// scheduler and the agent's reports leave it.
func workInstance(t *testing.T, s *Store, node uint, uuid, state, phase string) {
	t.Helper()
	if _, err := s.CreateInstance(&Instance{DeploymentID: fixtureDeploymentID(t, s), UUID: uuid, NodeID: node, State: state, Phase: phase}); err != nil {
		t.Fatal(err)
	}
}

// The active instances are exactly those that hold a claim on the node's
// cards: every state on the way up, running, draining and on the way out,
// and a failed sleep or wake order; not a stopped instance, nor a failed
// one outside a sleep. A node without instances counts none, and an
// instance that is not placed on a node counts for none.
func TestNodeFleetWorkCountsTheInstancesThatClaimCards(t *testing.T) {
	s := newTestStore(t)
	if got, err := s.NodeFleetWork(context.Background(), nil); err != nil || len(got) != 0 {
		t.Fatalf("empty fleet = %+v, %v", got, err)
	}
	busy := newHoldNode(t, s, "work-busy")
	busyRow := busy.report(proto.SysInfo{RuntimeDriver: "docker"})
	idle := newHoldNode(t, s, "work-idle").row()
	ended := newHoldNode(t, s, "work-ended").row()

	want := 0
	for i, state := range proto.InstanceStates() {
		workInstance(t, s, busyRow.ID, fmt.Sprintf("busy-%d", i), state, "")
		if state != proto.InstStopped && state != proto.InstFailed {
			want++
		}
	}
	workInstance(t, s, busyRow.ID, "busy-sleep-failed", proto.InstFailed, proto.PhaseSleep)
	want++
	workInstance(t, s, ended.ID, "ended-stopped", proto.InstStopped, "")
	workInstance(t, s, ended.ID, "ended-failed", proto.InstFailed, proto.PhaseImagePull)
	workInstance(t, s, 0, "unplaced", proto.InstPending, "")

	got, err := s.NodeFleetWork(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != busyRow.ID || got[1].ID != idle.ID || got[2].ID != ended.ID {
		t.Fatalf("fleet = %+v", got)
	}
	if got[0].ActiveInstances != want || want != 9 || got[1].ActiveInstances != 0 || got[2].ActiveInstances != 0 {
		t.Fatalf("active instances = %d/%d/%d, want %d/0/0", got[0].ActiveInstances, got[1].ActiveInstances, got[2].ActiveInstances, want)
	}
	// The hold facts are NodeFleet's, field for field.
	facts, err := s.NodeFleet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i := range facts {
		if !got[i].CreatedAt.Equal(facts[i].CreatedAt) {
			t.Fatalf("node %d created %s, want %s", i, got[i].CreatedAt, facts[i].CreatedAt)
		}
		a, b := got[i].NodeHoldFacts, facts[i]
		a.CreatedAt, b.CreatedAt = time.Time{}, time.Time{}
		if a != b {
			t.Fatalf("node %d facts = %+v, want %+v", i, a, b)
		}
	}
	if got[0].OwnedCards != 1 || got[0].GPUVendor != "nvidia" {
		t.Fatalf("busy node facts = %+v", got[0].NodeHoldFacts)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.NodeFleetWork(ctx, nil); err == nil {
		t.Fatal("a cancelled read succeeded")
	}
	if _, err := s.busyNodes(ctx, nil); err == nil {
		t.Fatal("a cancelled busy read succeeded")
	}
}

// The SQL test of an active instance selects exactly the rows the Go rule
// (proto.InstanceClaimsCards) calls active, for every known state, an empty
// one and one no list names, each with no phase, phase sleep and another
// phase.
//
//	go test ./internal/server/store -run TestActiveInstanceWhereIsTheClaimRule
func TestActiveInstanceWhereIsTheClaimRule(t *testing.T) {
	s := newTestStore(t)
	states := append(proto.InstanceStates(), "", "not_a_state")
	phases := []string{"", proto.PhaseSleep, proto.PhaseImagePull}
	want := map[string]bool{}
	for i, state := range states {
		for j, phase := range phases {
			uuid := fmt.Sprintf("claim-%d-%d", i, j)
			if err := s.DB().Exec("INSERT INTO instances (tenant_id, uuid, node_id, state, phase) VALUES (1, ?, 1, ?, ?)", uuid, state, phase).Error; err != nil {
				t.Fatal(err)
			}
			want[uuid] = proto.InstanceClaimsCards(state, phase)
		}
	}
	where, args := activeInstanceWhere()
	var got []string
	if err := s.DB().Raw("SELECT uuid FROM instances WHERE "+where, args...).Scan(&got).Error; err != nil {
		t.Fatal(err)
	}
	selected := map[string]bool{}
	for _, uuid := range got {
		selected[uuid] = true
	}
	for uuid, active := range want {
		if selected[uuid] != active {
			t.Errorf("%s: SQL selects %v, the rule says %v", uuid, selected[uuid], active)
		}
	}
	if len(want) != len(states)*len(phases) {
		t.Fatalf("rows = %d", len(want))
	}
}

// At the scale the platform targets (1000 nodes, 3000 instances) both
// reads walk the nodes by their primary key and look each one's instances
// up by idx_instances_node_id: no sort, no temporary b-tree, no scan of the
// instances. What the recovery rule reads finds the failed instances by
// idx_instances_state, their deployments by primary key, and those
// deployments' instances by idx_instances_deployment_id, with no scan of the
// instances either.
//
//	go test ./internal/server/store -run TestNodeWorkQueryPlans -v
func TestNodeWorkQueryPlans(t *testing.T) {
	s := newTestStore(t)
	const nodes, instances, deployments = 1000, 3000, 600
	db := s.DB()
	for i := 1; i <= nodes; i++ {
		if err := db.Exec("INSERT INTO nodes (id, uuid, gpu_count) VALUES (?, ?, 8)", i, fmt.Sprintf("plan-%d", i)).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= deployments; i++ {
		state := DeployActive
		if i%5 == 0 {
			state = DeployStopped
		}
		if err := db.Exec("INSERT INTO deployments (id, tenant_id, owner_account_id, name, node_id, desired_state) VALUES (?, 1, 1, ?, ?, ?)", i, fmt.Sprintf("plan-dep-%d", i), i%nodes+1, state).Error; err != nil {
			t.Fatal(err)
		}
	}
	states := proto.InstanceStates()
	for i := 0; i < instances; i++ {
		if err := db.Exec("INSERT INTO instances (tenant_id, uuid, node_id, deployment_id, state, phase) VALUES (1, ?, ?, ?, ?, '')",
			fmt.Sprintf("plan-inst-%d", i), i%nodes+1, i%deployments+1, states[i%len(states)]).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec("ANALYZE").Error; err != nil {
		t.Fatal(err)
	}
	fleetQuery, fleetArgs := nodeFleetWorkQuery()
	busyQuery, busyArgs := busyNodesQuery()
	for name, q := range map[string]struct {
		sql  string
		args []any
	}{"fleet": {fleetQuery, fleetArgs}, "busy": {busyQuery, busyArgs}} {
		plan := queryPlan(t, db, q.sql, q.args)
		t.Logf("%s: %s", name, plan)
		if strings.Contains(plan, "TEMP B-TREE") || strings.Contains(plan, "SCAN instances") ||
			!strings.Contains(plan, "idx_instances_node_id") {
			t.Fatalf("%s plan = %s", name, plan)
		}
	}
	// What recovery reads on every read: the versions of the active
	// deployments with a failed leader, by the failed instances' index, each
	// deployment's instances counted by idx_instances_deployment_id. And,
	// only for those whose version moved, their rows by primary key and by
	// the same index, and the listed nodes by primary key.
	versionsQuery, versionsArgs := recoveryVersionsQuery()
	depQuery, depArgs := recoveryDeploymentsQuery([]uint{1, 2, 3, 7, 11})
	instQuery, instArgs := recoveryInstancesQuery([]uint{1, 2, 3, 7, 11})
	nodesQuery, nodesArgs := recoveryNodesQuery([]uint{1, 5, 9})
	returnedDepsQuery, returnedDepsArgs := recoveryReturnedDeploymentsQuery([]uint{2, 4})
	returnedNodesQuery, returnedNodesArgs := recoveryReturnedNodesQuery([]string{"plan-3", "plan-8"})
	for name, q := range map[string]struct {
		sql   string
		args  []any
		index []string
	}{
		"recovery versions":     {versionsQuery, versionsArgs, []string{"idx_instances_state", "idx_instances_deployment_id"}},
		"recovery deployments":  {depQuery, depArgs, nil},
		"recovery instances":    {instQuery, instArgs, []string{"idx_instances_deployment_id"}},
		"recovery listed nodes": {nodesQuery, nodesArgs, nil},
		"returned deployments":  {returnedDepsQuery, returnedDepsArgs, nil},
		"returned nodes":        {returnedNodesQuery, returnedNodesArgs, []string{"idx_nodes_uuid"}},
	} {
		plan := queryPlan(t, db, q.sql, q.args)
		t.Logf("%s: %s", name, plan)
		if strings.Contains(plan, "TEMP B-TREE") || strings.Contains(plan, "SCAN instances") || strings.Contains(plan, "SCAN deployments") || strings.Contains(plan, "SCAN nodes") {
			t.Fatalf("%s plan = %s", name, plan)
		}
		for _, index := range q.index {
			if !strings.Contains(plan, index) {
				t.Fatalf("%s plan does not use %s: %s", name, index, plan)
			}
		}
	}
	start := time.Now()
	counted := 0
	recovery := fixedRecovery(func(rows RecoveryRows) map[uint]int {
		counted += len(rows.Deployments)
		return nil
	})
	got, err := s.NodeFleetWork(context.Background(), recovery)
	if err != nil || len(got) != nodes {
		t.Fatalf("fleet = %d nodes, %v", len(got), err)
	}
	busy, err := s.busyNodes(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fleet and busy reads of %d nodes and %d instances took %s", nodes, instances, time.Since(start))
	active := 0
	for _, n := range got {
		active += n.ActiveInstances
		if busy[n.ID] != (n.ActiveInstances > 0) {
			t.Fatalf("node %d: busy %v, active %d", n.ID, busy[n.ID], n.ActiveInstances)
		}
	}
	// Two in ten states are not active (stopped, failed outside a sleep).
	if active != instances*8/10 {
		t.Fatalf("active instances = %d, want %d", active, instances*8/10)
	}
	// The deployments the rule reads are the active ones (four in five)
	// with a failed instance.
	withFailure := map[int]bool{}
	for i := 0; i < instances; i++ {
		if d := i%deployments + 1; states[i%len(states)] == proto.InstFailed && d%5 != 0 {
			withFailure[d] = true
		}
	}
	want := len(withFailure)
	if counted != want || want == 0 {
		t.Fatalf("the recovery rule read %d deployments, want %d", counted, want)
	}
	// Nothing was written since: the next reads, the fleet's and the
	// watch's, count none of them again.
	counted = 0
	start = time.Now()
	if _, err := s.NodeFleetWork(context.Background(), recovery); err != nil {
		t.Fatal(err)
	}
	if _, err := s.busyNodes(context.Background(), recovery); err != nil {
		t.Fatal(err)
	}
	t.Logf("fleet and busy reads with %d deployments' counts kept took %s", want, time.Since(start))
	if counted != 0 {
		t.Fatalf("unchanged reads counted %d deployments again", counted)
	}
}

// queryPlan is the EXPLAIN QUERY PLAN of query, its details joined.
func queryPlan(t *testing.T, db *gorm.DB, query string, args []any) string {
	t.Helper()
	var rows []struct{ Detail string }
	if err := db.Raw("EXPLAIN QUERY PLAN "+query, args...).Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	var details []string
	for _, r := range rows {
		details = append(details, r.Detail)
	}
	return strings.Join(details, "; ")
}

// The watch announces a node when its active instances go from none to
// some and from some to none, and only then: a second instance, or the end
// of one of two, is not announced; an instance that ends in failure is.
func TestNodeWorkWatchAnnouncesANodeStartingAndEndingWork(t *testing.T) {
	s := newTestStore(t)
	a := newHoldNode(t, s, "watch-a").row()
	b := newHoldNode(t, s, "watch-b").row()
	next := fleetEvents(t, s)
	w := NewNodeWorkWatch(s, nil, time.Millisecond, time.Hour, nil)
	ctx := context.Background()
	now := time.Now()
	step := func() []NodeFleetChange {
		t.Helper()
		now = now.Add(time.Second)
		if err := w.refresh(ctx, now); err != nil {
			t.Fatal(err)
		}
		return next()
	}

	workInstance(t, s, a.ID, "before-arm", proto.InstRunning, "")
	wantFleet(t, step()) // unarmed: nothing is read or announced
	if err := w.Arm(ctx); err != nil {
		t.Fatal(err)
	}
	wantFleet(t, step()) // node a was busy before the watch was armed: no change since

	workInstance(t, s, b.ID, "b-1", proto.InstPending, "")
	wantFleet(t, step(), NodeFleetChange{b.ID, NodeWorkChanged})
	workInstance(t, s, b.ID, "b-2", proto.InstStarting, "")
	if err := s.SetInstanceState("b-1", proto.InstStopped, "done"); err != nil {
		t.Fatal(err)
	}
	wantFleet(t, step()) // still one active instance on b

	if err := s.SetInstanceFailed("b-2", proto.RuntimeFailure{Code: proto.ErrorContainerExited}, "exited"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteInstance("before-arm"); err != nil {
		t.Fatal(err)
	}
	got := step()
	slices.SortFunc(got, func(x, y NodeFleetChange) int { return int(x.NodeID) - int(y.NodeID) })
	wantFleet(t, got, NodeFleetChange{a.ID, NodeWorkChanged}, NodeFleetChange{b.ID, NodeWorkChanged})
	wantFleet(t, step()) // nothing changed since
}

// A failed read is reported and changes nothing: Arm stays unarmed and is
// tried again, and a refresh keeps the busy set it had, so the change it
// missed is announced by the next read that succeeds. Without an instance
// change the watch reads nothing until maxAge has passed.
func TestNodeWorkWatchSurvivesFailedReads(t *testing.T) {
	s := newTestStore(t)
	n := newHoldNode(t, s, "watch-fail").row()
	next := fleetEvents(t, s)
	w := NewNodeWorkWatch(s, nil, time.Millisecond, time.Minute, nil)
	broken := errors.New("read pool unavailable")
	var fail atomic.Bool
	var reads atomic.Int32
	w.read = func(ctx context.Context) (map[uint]bool, error) {
		reads.Add(1)
		if fail.Load() {
			return nil, broken
		}
		return s.busyNodes(ctx, nil)
	}
	ctx := context.Background()

	fail.Store(true)
	if err := w.Arm(ctx); !errors.Is(err, broken) {
		t.Fatalf("Arm = %v", err)
	}
	fail.Store(false)
	if err := w.Arm(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.Arm(ctx); err != nil || reads.Load() != 2 {
		t.Fatalf("an armed watch read again: %d reads, %v", reads.Load(), err)
	}

	now := time.Now()
	workInstance(t, s, n.ID, "fail-1", proto.InstRunning, "")
	fail.Store(true)
	if err := w.refresh(ctx, now.Add(time.Second)); !errors.Is(err, broken) {
		t.Fatalf("refresh = %v", err)
	}
	wantFleet(t, next())
	fail.Store(false)
	if err := w.refresh(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	wantFleet(t, next(), NodeFleetChange{n.ID, NodeWorkChanged})

	before := reads.Load()
	if err := w.refresh(ctx, now.Add(3*time.Second)); err != nil || reads.Load() != before {
		t.Fatalf("a refresh without an instance change read: %d reads, %v", reads.Load()-before, err)
	}
	// A change no event announced (another process's write) is seen once
	// maxAge has passed.
	if err := s.DB().Exec("UPDATE instances SET state = ? WHERE uuid = ?", proto.InstStopped, "fail-1").Error; err != nil {
		t.Fatal(err)
	}
	if err := w.refresh(ctx, now.Add(time.Minute)); err != nil || reads.Load() != before {
		t.Fatalf("a refresh before maxAge read: %d reads, %v", reads.Load()-before, err)
	}
	if err := w.refresh(ctx, now.Add(2*time.Second+time.Minute)); err != nil {
		t.Fatal(err)
	}
	wantFleet(t, next(), NodeFleetChange{n.ID, NodeWorkChanged})
}

// Run announces on its own, backs off after a failed read and returns when
// its context ends.
func TestNodeWorkWatchRunAnnouncesAndStops(t *testing.T) {
	s := newTestStore(t)
	n := newHoldNode(t, s, "watch-run").row()
	sub := s.Bus.Subscribe(16, NodeFleetTopic)
	defer sub.Close()
	w := NewNodeWorkWatch(s, nil, 10*time.Millisecond, time.Hour, nil)
	var failures atomic.Int32
	w.read = func(ctx context.Context) (map[uint]bool, error) {
		if failures.Add(1) <= 3 && failures.Load() > 1 {
			return nil, errors.New("busy read failed")
		}
		return s.busyNodes(ctx, nil)
	}
	if err := w.Arm(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	workInstance(t, s, n.ID, "run-1", proto.InstRunning, "")
	select {
	case ev := <-sub.C():
		if c, ok := NodeFleetChangeOf(ev); !ok || c != (NodeFleetChange{n.ID, NodeWorkChanged}) {
			t.Fatalf("event %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run announced nothing")
	}
	if failures.Load() < 4 {
		t.Fatalf("%d reads: the failed reads were not retried", failures.Load())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return when its context ended")
	}
}
