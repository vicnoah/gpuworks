package deployment

import (
	"context"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// ADR 0074, 2026-12-04 amendment: a running instance on a node that awaits
// reconnection (online in the database, no session in this process) keeps
// the deployment running; once the node has really gone offline, the
// deployment reads offline. Each case reads the deployment through the rows a
// request builds (NewStoreRowsWithConnections), with the session fact this
// process has.
func TestARunningInstanceKeepsItsDeploymentRunningOnlyWhileItsNodeAwaitsReconnection(t *testing.T) {
	cases := []struct {
		name string
		// node puts the node's row in the case's state; session is whether
		// this process holds the node's session.
		node    func(t *testing.T, st *store.Store, uuid string)
		session bool
		want    string
	}{
		{name: "session here", session: true, want: "running"},
		{name: "online row, no session here: awaiting reconnection", want: "running"},
		{name: "the stale sweep wrote it offline after the window", want: "offline", node: func(t *testing.T, st *store.Store, uuid string) {
			old := time.Now().UTC().Add(-2 * time.Minute)
			if err := st.DB().Model(&store.Node{}).Where("uuid = ?", uuid).Update("last_seen_at", old).Error; err != nil {
				t.Fatal(err)
			}
			if err := st.MarkStaleOffline(context.Background(), 90*time.Second); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a session end wrote it offline", want: "offline", node: func(t *testing.T, st *store.Store, uuid string) {
			if err := st.SetNodeState(uuid, store.NodeStateOffline); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a second rank on a node gone offline outweighs this one awaiting reconnection", want: "offline", node: func(t *testing.T, st *store.Store, uuid string) {
			gone, err := st.RegisterNode("gone-node", store.HashToken("gone-node"), "gone-node")
			if err != nil {
				t.Fatal(err)
			}
			if err := st.SetNodeState(gone.UUID, store.NodeStateOffline); err != nil {
				t.Fatal(err)
			}
			node, err := st.NodeByUUID(uuid)
			if err != nil {
				t.Fatal(err)
			}
			insts, err := st.InstancesForNode(node.ID)
			if err != nil || len(insts) != 1 {
				t.Fatalf("instances on the node: %v %v", insts, err)
			}
			if _, err := st.CreateInstance(&store.Instance{UUID: "reconnect-rank-1", DeploymentID: insts[0].DeploymentID, NodeID: gone.ID, State: proto.InstRunning, APIPort: 30001}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "offline and recovery is bringing it back (shown connecting)", want: "offline", node: func(t *testing.T, st *store.Store, uuid string) {
			if err := st.SetNodeState(uuid, store.NodeStateOffline); err != nil {
				t.Fatal(err)
			}
			if err := st.SetNodeRecoveryPhase(uuid, store.RecoveryPhaseProbing, 1, nil, store.RecoveryError{}); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, node, dep := reconnectFixture(t)
			if tc.node != nil {
				tc.node(t, st, node.UUID)
			}
			rows := NewStoreRowsWithConnections(st, nil, func(uuid string) bool { return tc.session && uuid == node.UUID })
			insts, err := st.InstancesForDeployment(dep.ID)
			if err != nil {
				t.Fatal(err)
			}
			shown := rows.Node(node.ID)
			if got := runtimeStateAt(rows, dep, insts, nil, time.Now()); got != tc.want {
				t.Fatalf("runtime_state = %q, want %q (node shown %q, recovery %q)", got, tc.want, shown.State, shown.RecoveryPhase)
			}
			if got := State(rows, dep, insts); got != tc.want {
				t.Fatalf("state = %q, want %q", got, tc.want)
			}
		})
	}
}

// reconnectFixture is an active deployment with one running instance on a
// node that is online in the database and has been seen.
func reconnectFixture(t *testing.T) (*store.Store, *store.Node, *store.Deployment) {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node, err := st.RegisterNode("reconnect-node", store.HashToken("reconnect-node"), "reconnect-node")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetNodeState(node.UUID, store.NodeStateOnline); err != nil {
		t.Fatal(err)
	}
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/reconnect", Revision: "main", Name: "org/reconnect"})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{Name: "reconnect", ModelID: model.ID, NodeID: node.ID, Replicas: 1, State: store.DeployActive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "reconnect-instance", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning, APIPort: 30000}); err != nil {
		t.Fatal(err)
	}
	return st, node, dep
}
