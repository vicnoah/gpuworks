package store

import (
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// SetNodesOfflineAt writes each node offline with the last-seen time it was
// given (its session's end), in one transaction, and publishes each node's
// change after the commit as SetNodeState does; nodes not named keep their
// row (ADR 0110 decision 12.5).
//
//	go test ./internal/server/store -count=1 -run '^TestSetNodesOfflineAtWritesEachNodesEndTime$'
func TestSetNodesOfflineAtWritesEachNodesEndTime(t *testing.T) {
	st, err := Open(memdb.DSN(t, "node_offline_at"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, uuid := range []string{"a", "b", "kept"} {
		if _, err := st.RegisterNode(uuid, HashToken(uuid), uuid); err != nil {
			t.Fatal(err)
		}
		if err := st.SetNodeState(uuid, NodeStateOnline); err != nil {
			t.Fatal(err)
		}
	}
	kept, err := st.NodeByUUID("kept")
	if err != nil {
		t.Fatal(err)
	}
	events := st.Bus.Subscribe(16, "node")
	defer events.Close()
	endA := time.Date(2026, 12, 5, 12, 0, 1, 0, time.FixedZone("UTC+08", 8*60*60))
	endB := time.Date(2026, 12, 5, 4, 0, 2, 0, time.UTC)
	if err := st.SetNodesOfflineAt(map[string]time.Time{"a": endA, "b": endB, "missing": endB}); err != nil {
		t.Fatal(err)
	}
	for uuid, want := range map[string]time.Time{"a": endA, "b": endB} {
		n, err := st.NodeByUUID(uuid)
		if err != nil {
			t.Fatal(err)
		}
		if n.State != NodeStateOffline || n.LastSeenAt == nil || !n.LastSeenAt.Equal(want) {
			t.Fatalf("node %s: state %s, last seen %v; want offline at %v", uuid, n.State, n.LastSeenAt, want)
		}
	}
	if n, err := st.NodeByUUID("kept"); err != nil || n.State != NodeStateOnline || !n.LastSeenAt.Equal(*kept.LastSeenAt) {
		t.Fatalf("a node not named was changed: %+v, %v", n, err)
	}
	seen := map[string]string{}
	for seen["a"] == "" || seen["b"] == "" {
		select {
		case ev := <-events.C():
			seen[ev.Key] = ev.Reason
		case <-time.After(time.Second):
			t.Fatalf("node events after the write: %v; want a and b", seen)
		}
	}
	for _, uuid := range []string{"a", "b"} {
		if seen[uuid] != "state:"+NodeStateOffline {
			t.Fatalf("node %s published %q", uuid, seen[uuid])
		}
	}
	if err := st.SetNodesOfflineAt(nil); err != nil {
		t.Fatalf("an empty batch: %v", err)
	}
}
