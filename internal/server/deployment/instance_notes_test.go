package deployment

import (
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// noteRows answers the reads InstanceNotes makes and counts them.
type noteRows struct {
	Rows
	nodes        map[uint]*store.Node
	held         map[uint][]store.GPU
	heldCalls    int
	runtimeCalls int
	nodeReads    int
	asked        [][]uint
}

func (r *noteRows) Node(id uint) *store.Node {
	r.nodeReads++
	return r.nodes[id]
}

func (r *noteRows) NodesWithoutRuntime(nodeIDs []uint) map[uint]store.Node {
	r.runtimeCalls++
	out := map[uint]store.Node{}
	for _, id := range nodeIDs {
		if node := r.nodes[id]; node != nil && proto.RuntimeUnavailable(node.RuntimeGPUBlocked) {
			out[id] = *node
		}
	}
	return out
}

func (r *noteRows) HeldCards(nodeIDs []uint) map[uint][]store.GPU {
	r.heldCalls++
	r.asked = append(r.asked, append([]uint(nil), nodeIDs...))
	out := map[uint][]store.GPU{}
	for _, id := range nodeIDs {
		if cards := r.held[id]; len(cards) > 0 {
			out[id] = cards
		}
	}
	return out
}

const gib62 = `[{"pid":41235,"name":"python3","memory_bytes":67089334272}]`

func heldCard(nodeID uint, index int, processes string) store.GPU {
	return store.GPU{NodeID: nodeID, Index: index, MemoryTotal: 143771 << 20, ForeignProcesses: processes}
}

func TestInstanceNotesFollowWhatSharesTheCards(t *testing.T) {
	rows := &noteRows{
		nodes: map[uint]*store.Node{1: {ID: 1, UUID: "n1"}, 2: {ID: 2, UUID: "n2"}},
		held: map[uint][]store.GPU{
			1: {heldCard(1, 0, gib62), heldCard(1, 2, `[{"pid":7,"name":"x"}]`)},
		},
	}
	insts := []store.Instance{
		{UUID: "known", NodeID: 1, State: proto.InstRunning, GPUIndexes: "[0]"},
		{UUID: "unknown", NodeID: 1, State: proto.InstRunning, GPUIndexes: "[2]"},
		{UUID: "tp-two", NodeID: 1, State: proto.InstRunning, GPUIndexes: "[0,1]"},
		{UUID: "clean", NodeID: 1, State: proto.InstRunning, GPUIndexes: "[1]"},
		{UUID: "other-node", NodeID: 2, State: proto.InstRunning, GPUIndexes: "[0]"},
		{UUID: "stopped", NodeID: 1, State: proto.InstStopped, GPUIndexes: "[0]"},
	}
	notes := InstanceNotes(rows, insts)
	known := []messages.Warning{{Code: messages.InstanceCardSharedOutside, Params: map[string]any{
		"gpu_indexes": []int{0}, "foreign_bytes": int64(67089334272), "foreign_gib": "62.5"}}}
	if !reflect.DeepEqual(notes["known"], known) {
		t.Fatalf("known = %+v", notes["known"])
	}
	if !reflect.DeepEqual(notes["tp-two"], known) {
		t.Fatalf("a TP group with one shared card = %+v", notes["tp-two"])
	}
	unknown := []messages.Warning{{Code: messages.InstanceCardSharedOutsideUnknown, Params: map[string]any{"gpu_indexes": []int{2}}}}
	if !reflect.DeepEqual(notes["unknown"], unknown) {
		t.Fatalf("unknown = %+v", notes["unknown"])
	}
	for _, uuid := range []string{"clean", "other-node", "stopped"} {
		if len(notes[uuid]) != 0 {
			t.Fatalf("%s has notes %+v", uuid, notes[uuid])
		}
	}
	// One read for every node the live instances run on, whatever their count.
	if rows.heldCalls != 1 || !reflect.DeepEqual(rows.asked[0], []uint{1, 2}) {
		t.Fatalf("held card reads = %d %v", rows.heldCalls, rows.asked)
	}
}

// Notes are derived on read: they go when the processes go, and an
// instance that is gone has none left to show.
func TestInstanceNotesClearWithTheirCause(t *testing.T) {
	rows := &noteRows{nodes: map[uint]*store.Node{1: {ID: 1}}, held: map[uint][]store.GPU{1: {heldCard(1, 0, gib62)}}}
	inst := store.Instance{UUID: "beside", NodeID: 1, State: proto.InstRunning, GPUIndexes: "[0]"}
	if notes := InstanceNotes(rows, []store.Instance{inst}); len(notes["beside"]) != 1 {
		t.Fatalf("notes = %+v", notes)
	}
	rows.held = map[uint][]store.GPU{}
	if notes := InstanceNotes(rows, []store.Instance{inst}); len(notes["beside"]) != 0 {
		t.Fatalf("after the processes left = %+v", notes)
	}
	rows.held = map[uint][]store.GPU{1: {heldCard(1, 0, gib62)}}
	if notes := InstanceNotes(rows, nil); len(notes) != 0 || rows.heldCalls != 2 {
		t.Fatalf("no instances = %+v, reads %d", notes, rows.heldCalls)
	}
}

// The note states a fact, whatever let the instance onto the card: a
// whole-card instance an operator allowed onto a held card, or an agent too
// old to share, shows it as well.
func TestInstanceNotesAreFactsNotAdmissionVerdicts(t *testing.T) {
	rows := &noteRows{
		nodes: map[uint]*store.Node{1: {ID: 1, PartitionSafetyProtocol: 0}},
		held:  map[uint][]store.GPU{1: {heldCard(1, 0, gib62)}},
	}
	whole := store.Instance{UUID: "whole", NodeID: 1, State: proto.InstRunning, GPUIndexes: "[0]"}
	if notes := InstanceNotes(rows, []store.Instance{whole}); len(notes["whole"]) != 1 || notes["whole"][0].Code != messages.InstanceCardSharedOutside {
		t.Fatalf("notes = %+v", notes)
	}
}

// Only an instance whose row still means it is on its cards gets a note: a
// failed attempt kept as history, or one awaiting removal, holds no card and
// runs nothing, so a process outside the platform there explains nothing
// about it. One draining or being removed is still on its cards.
func TestInstanceNotesSkipFinishedInstances(t *testing.T) {
	rows := &noteRows{held: map[uint][]store.GPU{1: {heldCard(1, 0, gib62)}}}
	var insts []store.Instance
	for _, state := range []string{proto.InstRunning, proto.InstDraining, proto.InstRemoving, proto.InstStopped, proto.InstFailed, proto.InstPendingRemoval} {
		insts = append(insts, store.Instance{UUID: state, NodeID: 1, State: state, GPUIndexes: "[0]"})
	}
	notes := InstanceNotes(rows, insts)
	for _, state := range []string{proto.InstRunning, proto.InstDraining, proto.InstRemoving} {
		if len(notes[state]) != 1 {
			t.Fatalf("%s notes = %+v, want one", state, notes[state])
		}
	}
	for _, state := range []string{proto.InstStopped, proto.InstFailed, proto.InstPendingRemoval} {
		if len(notes[state]) != 0 {
			t.Fatalf("%s notes = %+v, want none", state, notes[state])
		}
	}
}

// The notes read the held cards once and nothing per instance: a pool
// deployment's detail with a replica on each of many held nodes costs one
// query, not one node read per replica.
func TestInstanceNotesReadNothingPerInstance(t *testing.T) {
	rows := &noteRows{held: map[uint][]store.GPU{}}
	var insts []store.Instance
	for id := uint(1); id <= 5; id++ {
		rows.held[id] = []store.GPU{heldCard(id, 0, gib62)}
		insts = append(insts, store.Instance{UUID: fmt.Sprint(id), NodeID: id, State: proto.InstRunning, GPUIndexes: "[0]"})
	}
	if notes := InstanceNotes(rows, insts); len(notes) != 5 {
		t.Fatalf("notes = %+v", notes)
	}
	if rows.heldCalls != 1 || rows.nodeReads != 0 {
		t.Fatalf("held card reads %d, node reads %d; want 1 and 0", rows.heldCalls, rows.nodeReads)
	}
}

// StoreRows answers the held cards of many nodes with one indexed query,
// whatever the number of nodes, and only the held cards.
func TestStoreRowsHeldCardsIsOneQuery(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "deployment_held_cards_query"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var ids []uint
	for i := range 4 {
		name := fmt.Sprintf("held-%d", i)
		node, err := st.RegisterNode(name, store.HashToken(name), name)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, node.ID)
		for index := range 2 {
			card := &store.GPU{NodeID: node.ID, Index: index, UUID: fmt.Sprintf("%s-%d", name, index), MemoryTotal: 80 << 30}
			if index == 0 {
				card.ForeignProcesses = gib62
			}
			if err := st.DB().Create(card).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	var queries atomic.Int64
	if err := st.DB().Callback().Query().After("gorm:query").Register("count_held_card_queries", func(*gorm.DB) { queries.Add(1) }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.DB().Callback().Query().Remove("count_held_card_queries") })
	held := NewStoreRows(st, nil).HeldCards(ids)
	if got := queries.Load(); got != 1 {
		t.Fatalf("queries = %d, want 1", got)
	}
	if len(held) != len(ids) {
		t.Fatalf("held = %+v", held)
	}
	for _, id := range ids {
		if cards := held[id]; len(cards) != 1 || cards[0].Index != 0 {
			t.Fatalf("node %d held = %+v", id, cards)
		}
	}
}

// A node whose runtime never came up (ADR 0097) can start, check or remove
// none of its instances. Each live instance there says so, a replica placed
// just before the node was cordoned included: it waits in pending, and this
// is the reason its deployment shows. It goes when the runtime comes back.
func TestInstanceNotesSayTheNodeHasNoRuntime(t *testing.T) {
	rows := &noteRows{
		nodes: map[uint]*store.Node{
			1: {ID: 1, UUID: "n1", Name: "kube-gpu-node", RuntimeDriver: "kube", RuntimeGPUBlocked: proto.RuntimeUnavailableUnreachable},
			2: {ID: 2, UUID: "n2", Name: "broken", RuntimeGPUBlocked: proto.RuntimeUnavailableSetupFailed},
			3: {ID: 3, UUID: "n3", Name: "no-plugin", RuntimeDriver: "docker", RuntimeGPUBlocked: "gpu_plugin_missing"},
		},
		held: map[uint][]store.GPU{},
	}
	insts := []store.Instance{
		{UUID: "placed-before-the-cordon", NodeID: 1, State: proto.InstPending, GPUIndexes: "[0]"},
		{UUID: "running-in-a-pod", NodeID: 1, State: proto.InstRunning, GPUIndexes: "[1]"},
		{UUID: "being-removed", NodeID: 1, State: proto.InstRemoving, GPUIndexes: "[1]"},
		{UUID: "failed-history", NodeID: 1, State: proto.InstFailed, GPUIndexes: "[0]"},
		{UUID: "setup-failed", NodeID: 2, State: proto.InstPending, GPUIndexes: "[0]"},
		{UUID: "plugin-missing", NodeID: 3, State: proto.InstPending, GPUIndexes: "[0]"},
	}
	notes := InstanceNotes(rows, insts)
	unreachable := []messages.Warning{{Code: messages.InstanceNodeRuntimeUnreachable, Params: map[string]any{"node": "kube-gpu-node"}}}
	for _, uuid := range []string{"placed-before-the-cordon", "running-in-a-pod", "being-removed"} {
		if !reflect.DeepEqual(notes[uuid], unreachable) {
			t.Fatalf("%s notes = %+v, want %+v", uuid, notes[uuid], unreachable)
		}
	}
	setup := []messages.Warning{{Code: messages.InstanceNodeRuntimeSetupFailed, Params: map[string]any{"node": "broken"}}}
	if !reflect.DeepEqual(notes["setup-failed"], setup) {
		t.Fatalf("setup-failed notes = %+v", notes["setup-failed"])
	}
	for _, uuid := range []string{"failed-history", "plugin-missing"} {
		if len(notes[uuid]) != 0 {
			t.Fatalf("%s notes = %+v, want none", uuid, notes[uuid])
		}
	}
	if rows.runtimeCalls != 1 || rows.nodeReads != 0 {
		t.Fatalf("runtime reads %d node reads %d, want one batched read", rows.runtimeCalls, rows.nodeReads)
	}
	rows.nodes[1].RuntimeGPUBlocked = ""
	if notes := InstanceNotes(rows, insts[:1]); len(notes) != 0 {
		t.Fatalf("after the runtime came back = %+v", notes)
	}
}

// Through the store: one query answers which of many nodes have no runtime,
// and only those.
func TestStoreRowsNodesWithoutRuntimeIsOneQuery(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "deployment_nodes_without_runtime"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ok := true
	var ids []uint
	for i, blocked := range []string{proto.RuntimeUnavailableUnreachable, "", "gpu_plugin_missing", proto.RuntimeUnavailableSetupFailed} {
		name := fmt.Sprintf("rt-%d", i)
		node, err := st.RegisterNode(name, store.HashToken(name), name)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, node.ID)
		if err := st.UpdateNodeStatus(name, proto.NodeStatus{GPUProbeOK: &ok, Sys: proto.SysInfo{Hostname: name, RuntimeGPUBlocked: blocked}}); err != nil {
			t.Fatal(err)
		}
	}
	var queries atomic.Int64
	if err := st.DB().Callback().Query().After("gorm:query").Register("count_runtime_queries", func(*gorm.DB) { queries.Add(1) }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.DB().Callback().Query().Remove("count_runtime_queries") })
	got := NewStoreRows(st, nil).NodesWithoutRuntime(ids)
	if n := queries.Load(); n != 1 {
		t.Fatalf("queries = %d, want 1", n)
	}
	if len(got) != 2 || got[ids[0]].RuntimeGPUBlocked != proto.RuntimeUnavailableUnreachable || got[ids[3]].RuntimeGPUBlocked != proto.RuntimeUnavailableSetupFailed || got[ids[0]].DisplayName() != "rt-0" {
		t.Fatalf("nodes without a runtime = %+v", got)
	}
}
