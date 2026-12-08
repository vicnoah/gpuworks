package store

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm/schema"

	"gpuworks.ai/gpuworks/internal/proto"
)

// fixedRecovery is a RecoveryCounts whose rule is count, with the default
// budget and an hour's maxAge.
func fixedRecovery(count func(rows RecoveryRows) map[uint]int) *RecoveryCounts {
	return NewRecoveryCounts(RecoveryRule{Count: func(rows RecoveryRows, _ int) map[uint]int { return count(rows) }, Attempts: func() int { return 3 }}, time.Hour)
}

// recoveryDeployment creates a deployment in state over nodes.
func recoveryDeployment(t *testing.T, s *Store, name string, state DeploymentState, nodes ...uint) *Deployment {
	t.Helper()
	dep, err := s.CreateDeployment(&Deployment{Name: name, NodeID: nodes[0], NodeIDs: string(mustJSON(nodes)), State: state})
	if err != nil {
		t.Fatal(err)
	}
	return dep
}

// recoveryInstance places an instance of dep on node in state; a follower
// rank is headless.
func recoveryInstance(t *testing.T, s *Store, dep *Deployment, node uint, uuid, state string, headless bool) {
	t.Helper()
	if _, err := s.CreateInstance(&Instance{UUID: uuid, DeploymentID: dep.ID, NodeID: node, State: state, Headless: headless}); err != nil {
		t.Fatal(err)
	}
}

// What the recovery rule reads is every active deployment with a failed
// leader, all of its instances (followers and those in any state too) with
// the columns the rule reads and no other, and the UUIDs of the nodes it
// lists that exist; not a deployment whose only failed instance is a
// follower, a stopped one, nor one with nothing failed. The counts the rule
// returns land on their nodes as RecoverableInstances, apart from the active
// instances, and a node with only recoverable ones runs work. Without a rule
// nothing more is read and nothing is counted.
func TestNodeFleetWorkReadsWhatTheRecoveryRuleNeeds(t *testing.T) {
	s := newTestStore(t)
	home := newHoldNode(t, s, "recover-home").row()
	peer := newHoldNode(t, s, "recover-peer").row()
	other := newHoldNode(t, s, "recover-other").row()
	const gone = 999 // listed, but no such node

	failed := recoveryDeployment(t, s, "failed-leader", DeployActive, home.ID, peer.ID, gone)
	recoveryInstance(t, s, failed, home.ID, "leader-failed", proto.InstFailed, false)
	recoveryInstance(t, s, failed, peer.ID, "follower-removing", proto.InstRemoving, true)
	recoveryInstance(t, s, failed, peer.ID, "replica-running", proto.InstRunning, false)
	follower := recoveryDeployment(t, s, "failed-follower", DeployActive, other.ID)
	recoveryInstance(t, s, follower, other.ID, "follower-failed", proto.InstFailed, true)
	stopped := recoveryDeployment(t, s, "stopped", DeployStopped, other.ID)
	recoveryInstance(t, s, stopped, other.ID, "stopped-failed", proto.InstFailed, false)
	healthy := recoveryDeployment(t, s, "healthy", DeployActive, other.ID)
	recoveryInstance(t, s, healthy, other.ID, "healthy-running", proto.InstRunning, false)

	if err := s.DB().Model(&Instance{}).Where("uuid = ?", "leader-failed").Updates(map[string]any{"container_id": "c-1", "measured": `{"x":1}`}).Error; err != nil {
		t.Fatal(err)
	}

	var read []RecoveryRows
	count := fixedRecovery(func(rows RecoveryRows) map[uint]int {
		read = append(read, rows)
		return map[uint]int{home.ID: 2, gone: 1}
	})
	got, err := s.NodeFleetWork(context.Background(), count)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 1 {
		t.Fatalf("the rule was called %d times", len(read))
	}
	rows := read[0]
	if len(rows.Deployments) != 1 || rows.Deployments[0].ID != failed.ID || rows.Deployments[0].State != DeployActive || rows.Deployments[0].NodeIDs != failed.NodeIDs {
		t.Fatalf("deployments = %+v", rows.Deployments)
	}
	var uuids []string
	for _, inst := range rows.Instances {
		uuids = append(uuids, inst.UUID)
		if inst.DeploymentID != failed.ID {
			t.Fatalf("instance %s of deployment %d", inst.UUID, inst.DeploymentID)
		}
		if inst.UUID == "follower-removing" && !inst.Headless {
			t.Fatalf("the follower reads as a leader: %+v", inst)
		}
		if inst.UUID == "leader-failed" && (inst.State != proto.InstFailed || inst.ContainerID != "" || inst.Measured != "") {
			t.Fatalf("the failed leader reads %+v: a column the rule does not read was read, or one it reads was not", inst)
		}
	}
	slices.Sort(uuids)
	if !slices.Equal(uuids, []string{"follower-removing", "leader-failed", "replica-running"}) {
		t.Fatalf("instances = %v", uuids)
	}
	if rows.NodeUUIDs[home.ID] != home.UUID || rows.NodeUUIDs[peer.ID] != peer.UUID || rows.NodeUUIDs[gone] != "" || rows.NodeUUIDs[other.ID] != "" {
		t.Fatalf("node UUIDs = %v", rows.NodeUUIDs)
	}

	work := map[uint]NodeWork{}
	for _, w := range got {
		work[w.ID] = w
	}
	if len(got) != 3 {
		t.Fatalf("fleet = %+v", got)
	}
	if w := work[home.ID]; w.ActiveInstances != 0 || w.RecoverableInstances != 2 || !w.Working() {
		t.Fatalf("home = %+v", w)
	}
	if w := work[peer.ID]; w.ActiveInstances != 2 || w.RecoverableInstances != 0 || !w.Working() {
		t.Fatalf("peer = %+v", w)
	}
	if w := work[other.ID]; w.ActiveInstances != 1 || w.RecoverableInstances != 0 {
		t.Fatalf("other = %+v", w)
	}

	plain, err := s.NodeFleetWork(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range plain {
		if w.RecoverableInstances != 0 || w.ActiveInstances != work[w.ID].ActiveInstances {
			t.Fatalf("without a rule: %+v", w)
		}
	}
	if (NodeWork{}).Working() {
		t.Fatal("a node without instances runs work")
	}

	// With no active deployment failed the rule is not asked at all, and
	// nothing it counted before is kept.
	if err := s.SetInstanceState("leader-failed", proto.InstRemoving, "retired"); err != nil {
		t.Fatal(err)
	}
	read = nil
	after, err := s.NodeFleetWork(context.Background(), count)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 0 || len(count.byDeployment) != 0 {
		t.Fatalf("rows without a failure = %+v, kept %v", read, count.byDeployment)
	}
	for _, w := range after {
		if w.RecoverableInstances != 0 {
			t.Fatalf("without a failure: %+v", w)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.NodeFleetWork(ctx, count); err == nil {
		t.Fatal("a cancelled read succeeded")
	}
	if _, err := s.busyNodes(ctx, count); err == nil {
		t.Fatal("a cancelled busy read succeeded")
	}
}

// The busy set holds the nodes with an active instance and those the rule
// counts a recoverable instance on; a count of 0, and an instance placed on
// no node, add nothing.
func TestBusyNodesCountRecoverableWork(t *testing.T) {
	s := newTestStore(t)
	running := newHoldNode(t, s, "busy-running").row()
	failed := newHoldNode(t, s, "busy-failed").row()
	spent := newHoldNode(t, s, "busy-spent").row()
	dep := recoveryDeployment(t, s, "busy", DeployActive, running.ID, failed.ID, spent.ID)
	recoveryInstance(t, s, dep, running.ID, "busy-1", proto.InstRunning, false)
	recoveryInstance(t, s, dep, failed.ID, "busy-2", proto.InstFailed, false)
	recoveryInstance(t, s, dep, spent.ID, "busy-3", proto.InstFailed, false)
	busy, err := s.busyNodes(context.Background(), fixedRecovery(func(rows RecoveryRows) map[uint]int {
		if len(rows.Instances) != 3 {
			t.Errorf("rows = %+v", rows.Instances)
		}
		return map[uint]int{failed.ID: 1, spent.ID: 0, 0: 1}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(busy) != 2 || !busy[running.ID] || !busy[failed.ID] {
		t.Fatalf("busy = %v", busy)
	}
	busy, err = s.busyNodes(context.Background(), nil)
	if err != nil || len(busy) != 1 || !busy[running.ID] {
		t.Fatalf("busy without a rule = %v, %v", busy, err)
	}
}

// fakeRecoverable is a recovery rule a test sets the answer of.
type fakeRecoverable struct {
	mu     sync.Mutex
	counts map[uint]int
}

func (f *fakeRecoverable) set(counts map[uint]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts = counts
}

func (f *fakeRecoverable) count(RecoveryRows, int) map[uint]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts
}

// A replica that fails and may be recovered in place keeps its node at work:
// neither its failure nor its recovery is announced. The node is announced
// once the recovery can no longer happen, after the write that ends it, and,
// when no instance event marks that moment, within maxAge.
func TestNodeWorkWatchKeepsANodeBusyWhileItsReplicaMayRecover(t *testing.T) {
	s := newTestStore(t)
	n := newHoldNode(t, s, "watch-recover").row()
	dep := recoveryDeployment(t, s, "watch-recover", DeployActive, n.ID)
	next := fleetEvents(t, s)
	rule := &fakeRecoverable{}
	now := time.Now()
	recovery := NewRecoveryCounts(RecoveryRule{Count: rule.count, Attempts: func() int { return 3 }}, time.Minute)
	recovery.now = func() time.Time { return now }
	w := NewNodeWorkWatch(s, nil, time.Millisecond, time.Minute, recovery)
	ctx := context.Background()
	step := func(by time.Duration) []NodeFleetChange {
		t.Helper()
		now = now.Add(by)
		if err := w.refresh(ctx, now); err != nil {
			t.Fatal(err)
		}
		return next()
	}
	if err := w.Arm(ctx); err != nil {
		t.Fatal(err)
	}

	recoveryInstance(t, s, dep, n.ID, "first", proto.InstRunning, false)
	wantFleet(t, step(time.Second), NodeFleetChange{n.ID, NodeWorkChanged})

	rule.set(map[uint]int{n.ID: 1})
	if err := s.SetInstanceFailed("first", proto.RuntimeFailure{Code: proto.ErrorContainerExited}, "exited"); err != nil {
		t.Fatal(err)
	}
	wantFleet(t, step(time.Second)) // failed, but it may come back here

	rule.set(nil)
	recoveryInstance(t, s, dep, n.ID, "again", proto.InstStarting, false)
	wantFleet(t, step(time.Second)) // recovered: still at work

	rule.set(map[uint]int{n.ID: 1})
	if err := s.SetInstanceFailed("again", proto.RuntimeFailure{Code: proto.ErrorContainerExited}, "exited"); err != nil {
		t.Fatal(err)
	}
	wantFleet(t, step(time.Second))

	// The recovery can no longer happen, and nothing wrote an instance or
	// the deployment: the watch reads at maxAge after the last read, and the
	// deployment's count, as old as that, is counted again.
	rule.set(map[uint]int{n.ID: 0})
	wantFleet(t, step(30*time.Second))
	wantFleet(t, step(31*time.Second), NodeFleetChange{n.ID, NodeWorkChanged})
	wantFleet(t, step(time.Minute))
}

// Every instance column is either read for the recovery rule or named as
// not read, and none is both: a column added to Instance must be classified
// here, so the rule never reads a zero value where the row has one.
//
//	go test ./internal/server/store -run TestRecoveryReadsEveryColumnTheRuleNeeds -v
func TestRecoveryReadsEveryColumnTheRuleNeeds(t *testing.T) {
	s := newTestStore(t)
	sch, err := schema.Parse(&Instance{}, &sync.Map{}, s.DB().NamingStrategy)
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]bool{}
	for _, c := range recoveryInstanceColumns {
		read[c] = true
	}
	for _, c := range recoveryInstanceSkipped {
		if read[c] {
			t.Fatalf("column %s is both read and skipped", c)
		}
	}
	all := map[string]bool{}
	for _, f := range sch.Fields {
		if f.DBName == "" {
			continue
		}
		all[f.DBName] = true
		if !read[f.DBName] && !slices.Contains(recoveryInstanceSkipped, f.DBName) {
			t.Errorf("column %s (Instance.%s) is neither read for the recovery rule nor named as skipped", f.DBName, f.Name)
		}
	}
	for _, c := range append(slices.Clone(recoveryInstanceColumns), recoveryInstanceSkipped...) {
		if !all[c] {
			t.Errorf("column %s is not an Instance column", c)
		}
	}
}

// A deployment's recoverable instances are counted again only when what
// they are counted from moves: a write to one of its instances or to its
// row, an instance added or removed, a listed node removed, the retry
// budget, or maxAge passing. Otherwise its count is kept and none of its
// instances is read. Once it has no failed leader, or stops, its count is
// dropped.
//
//	go test ./internal/server/store -run TestRecoveryCountsCountAgainOnlyWhatMoved -v
func TestRecoveryCountsCountAgainOnlyWhatMoved(t *testing.T) {
	s := newTestStore(t)
	home := newHoldNode(t, s, "moved-home").row()
	peer := newHoldNode(t, s, "moved-peer").row()
	dep := recoveryDeployment(t, s, "moved", DeployActive, home.ID, peer.ID)
	recoveryInstance(t, s, dep, home.ID, "moved-failed", proto.InstFailed, false)
	recoveryInstance(t, s, dep, peer.ID, "moved-running", proto.InstRunning, false)
	quiet := recoveryDeployment(t, s, "quiet", DeployActive, peer.ID)
	recoveryInstance(t, s, quiet, peer.ID, "quiet-failed", proto.InstFailed, false)

	attempts := 3
	var counted []uint
	var budgets []int
	now := time.Now()
	recovery := NewRecoveryCounts(RecoveryRule{
		Count: func(rows RecoveryRows, budget int) map[uint]int {
			for _, d := range rows.Deployments {
				counted = append(counted, d.ID)
			}
			budgets = append(budgets, budget)
			out := map[uint]int{}
			for _, inst := range rows.Instances {
				if inst.State == proto.InstFailed && rows.NodeUUIDs[inst.NodeID] != "" {
					out[inst.NodeID]++
				}
			}
			return out
		},
		Attempts: func() int { return attempts },
	}, time.Minute)
	recovery.now = func() time.Time { return now }
	ctx := context.Background()
	read := func(why string, want ...uint) map[uint]int {
		t.Helper()
		counted = nil
		fleet, err := s.NodeFleetWork(ctx, recovery)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(counted)
		if !slices.Equal(counted, want) {
			t.Fatalf("%s: counted %v again, want %v", why, counted, want)
		}
		out := map[uint]int{}
		for _, w := range fleet {
			out[w.ID] = w.RecoverableInstances
		}
		return out
	}
	both := []uint{dep.ID, quiet.ID}
	if got := read("first read", both...); got[home.ID] != 1 || got[peer.ID] != 1 {
		t.Fatalf("first read = %v", got)
	}
	if got := read("nothing moved"); got[home.ID] != 1 || got[peer.ID] != 1 {
		t.Fatalf("kept counts = %v", got)
	}
	if _, err := s.busyNodes(ctx, recovery); err != nil || len(counted) != 0 {
		t.Fatalf("the watch's read counted %v again, %v", counted, err)
	}

	// Moves of the deployment's own rows count it again, and only it.
	if err := s.SetInstanceState("moved-running", proto.InstStarting, "restarting"); err != nil {
		t.Fatal(err)
	}
	read("an instance written", dep.ID)
	recoveryInstance(t, s, dep, peer.ID, "moved-added", proto.InstPending, false)
	read("an instance added", dep.ID)
	if err := s.DeleteInstance("moved-added"); err != nil {
		t.Fatal(err)
	}
	read("an instance removed", dep.ID)
	if err := s.DB().Model(&Deployment{}).Where("id = ?", dep.ID).Update("replicas", 2).Error; err != nil {
		t.Fatal(err)
	}
	read("the deployment written", dep.ID)
	now = now.Add(59 * time.Second)
	read("within maxAge")

	// What moves every deployment: the retry budget, and maxAge.
	attempts = 2
	read("the budget changed", both...)
	if budgets[len(budgets)-1] != 2 {
		t.Fatalf("budgets = %v", budgets)
	}
	now = now.Add(time.Minute)
	read("maxAge passed", both...)

	// A listed node gone (DeleteNode refuses a node a deployment lists; the
	// row is removed here directly): the deployments that list it are
	// counted again without it, though none of their rows moved.
	if err := s.DB().Exec("DELETE FROM nodes WHERE id = ?", home.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got := read("a listed node removed", dep.ID); got[home.ID] != 0 {
		t.Fatalf("after the node went = %v", got)
	}

	// A deployment that stops is no longer read, and its count is dropped.
	if err := s.SetDeploymentState(quiet.ID, DeployStopped); err != nil {
		t.Fatal(err)
	}
	if got := read("a deployment stopped"); got[peer.ID] != 0 {
		t.Fatalf("after the stop = %v", got)
	}
	if _, kept := recovery.byDeployment[quiet.ID]; kept || len(recovery.byDeployment) != 1 {
		t.Fatalf("kept after the stop = %v", recovery.byDeployment)
	}

	// A failed read keeps what was counted.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.NodeFleetWork(cancelled, recovery); err == nil {
		t.Fatal("a cancelled read succeeded")
	}
	if len(recovery.byDeployment) != 1 {
		t.Fatalf("a failed read dropped counts: %v", recovery.byDeployment)
	}
}

// The version query fills every part of a deployment's version from its
// rows: the deployment row's last write, how many instances it has, the
// newest one's id and the latest write to any of them. A part that reads as
// its zero value whatever the rows say would keep a count that moved.
//
//	go test ./internal/server/store -run TestRecoveryVersionsReadEveryPart -v
func TestRecoveryVersionsReadEveryPart(t *testing.T) {
	s := newTestStore(t)
	n := newHoldNode(t, s, "version-node").row()
	dep := recoveryDeployment(t, s, "version", DeployActive, n.ID)
	recoveryInstance(t, s, dep, n.ID, "version-failed", proto.InstFailed, false)
	recoveryInstance(t, s, dep, n.ID, "version-running", proto.InstRunning, false)
	read := func() recoveryVersionRow {
		t.Helper()
		var rows []recoveryVersionRow
		query, args := recoveryVersionsQuery()
		if err := s.DB().Raw(query, args...).Scan(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].ID != dep.ID {
			t.Fatalf("versions = %+v", rows)
		}
		return rows[0]
	}
	first := read()
	newest, err := s.InstanceByUUID("version-running")
	if err != nil {
		t.Fatal(err)
	}
	if first.Updated == "" || first.Instances != 2 || first.LastID != newest.ID || first.LastUpdate == "" {
		t.Fatalf("version = %+v: a part was not read", first)
	}
	time.Sleep(2 * time.Millisecond)
	if err := s.SetInstanceState("version-running", proto.InstStarting, "restarting"); err != nil {
		t.Fatal(err)
	}
	if second := read(); second.LastUpdate == first.LastUpdate || second.Updated != first.Updated || second.Instances != 2 {
		t.Fatalf("after an instance write the version is %+v, was %+v", second, first)
	}
}
