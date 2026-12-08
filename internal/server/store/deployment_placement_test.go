package store

import (
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// A PD placement is written only while the stored one is still the one the
// caller read (ADR 0131 decision 3): a write judged against an earlier read
// is ErrStateChanged and leaves the newer placement, and a deleted
// deployment is ErrNotFound.
func TestSetDeploymentPlacementWritesOnlyOverWhatWasRead(t *testing.T) {
	st, err := Open(memdb.DSN(t, "store_set_placement_test"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node, err := st.RegisterNode("placement-node", HashToken("placement-token"), "placement")
	if err != nil {
		t.Fatal(err)
	}
	const read = `{"pd":{"roles":{"prefill":{"units":[{"node_uuid":"a"},{"node_uuid":"a"}]}}}}`
	dep, err := st.CreateDeployment(&Deployment{ModelID: 1, NodeID: node.ID, State: "active", Replicas: 1, Placement: read})
	if err != nil {
		t.Fatal(err)
	}
	const shrunk = `{"pd":{"roles":{"prefill":{"units":[{"node_uuid":"a"}]}}}}`
	if err := st.SetDeploymentPlacement(dep.ID, read, shrunk, "[1]", node.ID); err != nil {
		t.Fatalf("write over what was read = %v", err)
	}
	// A second write judged against the same earlier read.
	const stale = `{"pd":{"roles":{"prefill":{"units":[{"node_uuid":"a"},{"node_uuid":"b"}]}}}}`
	if err := st.SetDeploymentPlacement(dep.ID, read, stale, "[1,2]", node.ID); !errors.Is(err, ErrStateChanged) {
		t.Fatalf("write over a stale read = %v, want ErrStateChanged", err)
	}
	got, err := st.GetDeployment(dep.ID)
	if err != nil || got.Placement != shrunk || got.NodeIDs != "[1]" {
		t.Fatalf("stored = %+v, %v; want the first write's placement", got, err)
	}
	if err := st.DeleteDeployment(dep.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDeploymentPlacement(dep.ID, shrunk, stale, "[1,2]", node.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("write to a deleted deployment = %v, want ErrNotFound", err)
	}
}

// The condition compares the column's text as stored, so the caller passes
// the text it read (Deployment.Placement), not one decoded and encoded
// again: a placement stored with its own key order and spacing, read and
// written back unchanged, is written, and the same document re-encoded is
// not the text that was read.
func TestSetDeploymentPlacementComparesTheTextAsRead(t *testing.T) {
	st, err := Open(memdb.DSN(t, "store_set_placement_text_test"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node, err := st.RegisterNode("text-node", HashToken("text-token"), "text")
	if err != nil {
		t.Fatal(err)
	}
	const stored = `{ "pd" : {"roles":{"prefill":{"units":[{"node_uuid":"a"}]}}}, "gpu_indexes":[0] }`
	dep, err := st.CreateDeployment(&Deployment{ModelID: 1, NodeID: node.ID, State: "active", Replicas: 1, Placement: stored})
	if err != nil {
		t.Fatal(err)
	}
	read, err := st.GetDeployment(dep.ID)
	if err != nil || read.Placement != stored {
		t.Fatalf("read placement = %q, %v; want the stored text", read.Placement, err)
	}
	if err := st.SetDeploymentPlacement(dep.ID, read.Placement, read.Placement, "[1]", node.ID); err != nil {
		t.Fatalf("writing back what was read = %v, want no conflict", err)
	}
	const reencoded = `{"gpu_indexes":[0],"pd":{"roles":{"prefill":{"units":[{"node_uuid":"a"}]}}}}`
	if err := st.SetDeploymentPlacement(dep.ID, reencoded, reencoded, "[1]", node.ID); !errors.Is(err, ErrStateChanged) {
		t.Fatalf("write over a re-encoded read = %v, want ErrStateChanged", err)
	}
}
