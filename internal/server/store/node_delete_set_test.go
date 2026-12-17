package store

import (
	"errors"
	"fmt"
	"strconv"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// nodeRowsLeft counts, per table keyed by node, the rows the nodes ids
// still have.
func nodeRowsLeft(t *testing.T, s *Store, ids []uint) map[string]int64 {
	t.Helper()
	left := map[string]int64{}
	for _, model := range nodeKeyedRows {
		var n int64
		if err := s.DB().Model(model).Where("node_id IN ?", ids).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		stmt := &gorm.Statement{DB: s.DB()}
		if err := stmt.Parse(model); err != nil {
			t.Fatal(err)
		}
		left[stmt.Schema.Table] = n
	}
	var nodes int64
	if err := s.DB().Model(&Node{}).Where("id IN ?", ids).Count(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	left["nodes"] = nodes
	return left
}

// uuidsOf answers the nodes' UUIDs, in order.
func uuidsOf(nodes []Node) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.UUID
	}
	return out
}

// Deleting forty nodes in a chunk runs the statements deleting one does,
// with nodes a deployment still uses among them in both (ADR 0138 decision
// 1): what keeps a node is read for the set, not per node. Each node used
// is refused with NODE_IN_USE and keeps every row, the others go with every
// row keyed by them, and a UUID that is no node answers ErrNotFound.
//
//	go test -tags tenantguard -count=1 -run '^TestDeleteNodesRunsNoStatementPerNode$' ./internal/server/store/
func TestDeleteNodesRunsNoStatementPerNode(t *testing.T) {
	deleteWith := func(free, used int) int {
		s := newNamedTestStore(t, fmt.Sprintf("%d-%d", free, used))
		nodes := seedNodeDeleteFleet(t, s, used+1+free, free)
		gone, kept := nodes[len(nodes)-free:], nodes[:used]
		log := logStatements(t, s)
		log.start()
		results, err := s.deleteNodes(append(append(uuidsOf(gone), uuidsOf(kept)...), "no-such-node"), nodeDeleteOptions{by: PlatformProcess})
		runs := log.stop()
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != free+used+1 {
			t.Fatalf("%d results for %d nodes asked", len(results), free+used+1)
		}
		for i, r := range results {
			switch {
			case i < free:
				if r.Err != nil || r.UUID != gone[i].UUID {
					t.Fatalf("free node %s: %v", r.UUID, r.Err)
				}
			case i < free+used:
				var inUse *InUseError
				if !errors.As(r.Err, &inUse) || inUse.Code != messages.ErrorNodeInUse || len(inUse.Referrers) != 1 || inUse.Referrers[0].Count == 0 {
					t.Fatalf("used node %s: err = %v, want NODE_IN_USE naming its deployments", r.UUID, r.Err)
				}
			default:
				if !errors.Is(r.Err, ErrNotFound) {
					t.Fatalf("unknown node: err = %v, want ErrNotFound", r.Err)
				}
			}
		}
		for table, n := range nodeRowsLeft(t, s, nodeIDsOf(gone)) {
			if n != 0 {
				t.Fatalf("%d free nodes: %d rows left in %s", free, n, table)
			}
		}
		for table, n := range nodeRowsLeft(t, s, nodeIDsOf(kept)) {
			if n == 0 && (table == "nodes" || table == "gpus" || table == "model_files" || table == "image_nodes") {
				t.Fatalf("a refused node lost its rows in %s", table)
			}
		}
		var tombstones int64
		s.DB().Model(&DeletedNode{}).Where("uuid IN ?", uuidsOf(nodes)).Count(&tombstones)
		if tombstones != int64(free) {
			t.Fatalf("%d tombstones for %d deleted nodes", tombstones, free)
		}
		return len(runs)
	}
	one, forty := deleteWith(1, 1), deleteWith(40, 10)
	if one != forty {
		t.Fatalf("deleting one node ran %d statements and forty ran %d: some statement runs per node", one, forty)
	}
}

// A node's pushed state goes with it: the holds and capacity keeps that
// name it and the notice parameters of its hold, which no owner's next push
// would clear once the node is gone (ADR 0138 decision 7). Another node's
// stay.
//
//	go test -tags tenantguard -count=1 -run '^TestDeletingANodeClearsItsPushedState$' ./internal/server/store/
func TestDeletingANodeClearsItsPushedState(t *testing.T) {
	s := newTestStore(t)
	gone, err := s.RegisterNode("held-gone", HashToken("g"), "held-gone")
	if err != nil {
		t.Fatal(err)
	}
	stays, err := s.RegisterNode("held-stays", HashToken("s"), "held-stays")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []*Node{gone, stays} {
		id := int64(n.ID)
		rows := []any{
			&pstate.NodeHold{Owner: "acme_ops", NodeID: id, Code: "ACME_MAINTENANCE"},
			&pstate.CapacityKeep{Owner: "acme_authority", NodeID: id},
			&pstate.NoticeParam{Owner: "acme_ops", Kind: extapi.KindNodeHolds, Entry: strconv.FormatInt(id, 10), Slot: pstate.SlotNode, Key: "ticket", Str: str("OPS-1")},
		}
		for _, row := range rows {
			if err := s.DB().Create(row).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.DeleteNode(gone.UUID); err != nil {
		t.Fatal(err)
	}
	count := func(model any, where string, arg any) int64 {
		var n int64
		if err := s.DB().Model(model).Where(where, arg).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, c := range []struct {
		node uint
		want int64
	}{{gone.ID, 0}, {stays.ID, 1}} {
		holds := count(&pstate.NodeHold{}, "node_id = ?", c.node)
		keeps := count(&pstate.CapacityKeep{}, "node_id = ?", c.node)
		params := count(&pstate.NoticeParam{}, "entry = ?", strconv.FormatUint(uint64(c.node), 10))
		if holds != c.want || keeps != c.want || params != c.want {
			t.Fatalf("node %d: %d holds, %d keeps, %d notice params; want %d each", c.node, holds, keeps, params, c.want)
		}
	}
}

// A node deletion is announced only once it commits, and one whose last
// statement fails leaves everything as it was: the node, every row keyed by
// it, no tombstone and no announcement.
//
//	go test -tags tenantguard -count=1 -run '^TestANodeDeletionIsAnnouncedOnlyOnceItCommits$' ./internal/server/store/
func TestANodeDeletionIsAnnouncedOnlyOnceItCommits(t *testing.T) {
	s := newTestStore(t)
	nodes := seedNodeDeleteFleet(t, s, 3, 3)
	ids := nodeIDsOf(nodes)
	before := nodeRowsLeft(t, s, ids)
	sub := s.Bus.Subscribe(16, NodeFleetTopic)
	defer sub.Close()

	failing := true
	var waitingAtLastStatement int
	const callback = "test:node_delete_last_statement"
	if err := s.db.Callback().Delete().Before("gorm:delete").Register(callback, func(db *gorm.DB) {
		if db.Statement.Table != "nodes" {
			return
		}
		waitingAtLastStatement += len(sub.C())
		if failing {
			_ = db.AddError(fmt.Errorf("disk I/O error"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.db.Callback().Delete().Remove(callback) })

	if _, err := s.DeleteNodes(uuidsOf(nodes)); err == nil {
		t.Fatal("a failed last statement reported success")
	}
	if len(sub.C()) != 0 {
		t.Fatalf("a deletion that rolled back announced %d events", len(sub.C()))
	}
	after := nodeRowsLeft(t, s, ids)
	for table, n := range before {
		if after[table] != n {
			t.Fatalf("a rolled-back deletion left %d of %d rows in %s", after[table], n, table)
		}
	}
	var tombstones int64
	s.DB().Model(&DeletedNode{}).Count(&tombstones)
	if tombstones != 0 {
		t.Fatalf("a rolled-back deletion left %d tombstones", tombstones)
	}

	failing = false
	results, err := s.DeleteNodes(uuidsOf(nodes))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Err != nil {
			t.Fatalf("%s: %v", r.UUID, r.Err)
		}
	}
	if waitingAtLastStatement != 0 {
		t.Fatalf("%d events were on the bus before the deletion committed", waitingAtLastStatement)
	}
	announced := map[uint]bool{}
	for len(sub.C()) > 0 {
		if c, ok := NodeFleetChangeOf(<-sub.C()); ok && c.Kind == NodeDeleted {
			announced[c.NodeID] = true
		}
	}
	for _, id := range ids {
		if !announced[id] {
			t.Fatalf("node %d was not announced deleted after the commit (announced %v)", id, announced)
		}
	}
}

// One node whose rows cannot be deleted keeps only itself: its chunk's
// transaction fails, is tried again one node per transaction, and the
// other nodes go, each with its result; the failed node answers its error
// and so does the call. The failing row is a leaving instance that holds a
// card and belongs to no deployment, whose INSTANCE_REMOVED event has no
// deployment to be written under.
//
//	go test -tags tenantguard -count=1 -run '^TestOneNodeThatCannotGoKeepsOnlyItself$' ./internal/server/store/
func TestOneNodeThatCannotGoKeepsOnlyItself(t *testing.T) {
	s := newTestStore(t)
	nodes := seedNodeDeleteFleet(t, s, 3, 3)
	bad := Instance{TenantID: DefaultTenantID, UUID: "orphan-leaving", NodeID: nodes[1].ID, State: proto.InstPendingRemoval, GPUIndexes: "[0]"}
	if err := s.DB().Create(&bad).Error; err != nil {
		t.Fatal(err)
	}
	deleted := s.Bus.Subscribe(16, NodeFleetTopic)
	defer deleted.Close()
	results, err := s.DeleteNodes(uuidsOf(nodes))
	if !errors.Is(err, errEventWithoutDeployment) {
		t.Fatalf("err = %v, want the failed node's error", err)
	}
	if len(results) != 3 {
		t.Fatalf("%d results for three nodes", len(results))
	}
	for i, r := range results {
		if r.UUID != nodes[i].UUID {
			t.Fatalf("result %d is %s, want %s: results keep the order asked", i, r.UUID, nodes[i].UUID)
		}
		if failed := i == 1; failed != (r.Err != nil) || (failed && !errors.Is(r.Err, errEventWithoutDeployment)) {
			t.Fatalf("node %d: err = %v", i, r.Err)
		}
	}
	left := nodeRowsLeft(t, s, []uint{nodes[0].ID, nodes[2].ID})
	kept := nodeRowsLeft(t, s, []uint{nodes[1].ID})
	if left["nodes"] != 0 || left["gpus"] != 0 || kept["nodes"] != 1 || kept["gpus"] != scaleCardsPerNode {
		t.Fatalf("the others left %v; the failed node kept %v", left, kept)
	}
	announced := 0
	for len(deleted.C()) > 0 {
		if c, ok := NodeFleetChangeOf(<-deleted.C()); ok && c.Kind == NodeDeleted {
			announced++
		}
	}
	if announced != 2 {
		t.Fatalf("%d nodes announced deleted, want the two that went", announced)
	}
}
