package store

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func TestSyncingImageNodesListsOnlyTransfersInFlight(t *testing.T) {
	st, err := Open(memdb.DSN(t, "syncing_image_nodes_test"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if rows, err := st.SyncingImageNodes(); err != nil || len(rows) != 0 {
		t.Fatalf("an empty store lists %d rows, err %v", len(rows), err)
	}
	image, err := st.UpsertImage(&Image{ImageRef: "quay.io/team/runner:inflight", Engine: "vllm", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	states := []string{ImageStateSyncing, ImageStatePresent, ImageStateFailed, ImageStatePulling, ImageStateAbsent}
	var syncing uint
	for i, state := range states {
		node, _, err := st.CreateNodePending("inflight-" + state)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			syncing = node.ID
		}
		if _, err := st.UpsertImageNode(&ImageNode{ImageVersionID: image.ID, ImageID: image.ID, NodeID: node.ID, State: state, Source: "url"}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := st.SyncingImageNodes()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].NodeID != syncing || rows[0].ImageID != image.ID || rows[0].State != ImageStateSyncing {
		t.Fatalf("rows = %+v", rows)
	}
}
