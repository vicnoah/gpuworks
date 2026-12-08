package proxy

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/proxy/storeplane"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// ServesNow is the health check's readiness (GWKS-628): a running, awake
// replica in the route snapshot on a connected node. The node's connection
// is read live, so a node coming back is seen without a rebuild; a
// multi-node deployment, whose ranks the gateway reads per request, is not
// told.
func TestServesNowIsARoutedReplicaOnAConnectedNode(t *testing.T) {
	st, err := store.Open("file:serves_now?mode=memory&cache=shared", bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/model", Revision: "main", Name: "model"})
	if err != nil {
		t.Fatal(err)
	}
	node, err := st.RegisterNode("serves-now-node", store.HashToken("serves-now-node"), "serves-now-node")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{ModelID: model.ID, NodeID: node.ID, ServedName: "model", Engine: "vllm", State: store.DeployActive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "serves-now-instance", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning, APIPort: 30001}); err != nil {
		t.Fatal(err)
	}
	multi, err := createDeployment(st, &store.Deployment{ModelID: model.ID, NodeID: node.ID, ServedName: "multi", Engine: "vllm", State: store.DeployActive, NNodes: 2})
	if err != nil {
		t.Fatal(err)
	}
	online := map[string]bool{}
	p := New(storeplane.New(st), storeNetworks(st), readinessTestHub{online: online}, nil, 0)
	p.Close() // keep the snapshot, stop its refresh
	p.routes.rebuild()

	check := func(name string, id uint, wantReady, wantKnown bool) {
		t.Helper()
		if ready, known := p.ServesNow(id); ready != wantReady || known != wantKnown {
			t.Errorf("%s: ServesNow = (%v, %v), want (%v, %v)", name, ready, known, wantReady, wantKnown)
		}
	}
	check("node offline", dep.ID, false, true)
	online[node.UUID] = true
	check("node back", dep.ID, true, true)
	check("multi-node", multi.ID, false, false)
	check("not routed", dep.ID+100, false, true)

	if err := st.UpdateInstanceStatus(proto.InstanceStatus{UUID: "serves-now-instance", State: proto.InstRunning, SleepLevel: 1, Phase: proto.PhaseSleep}); err != nil {
		t.Fatal(err)
	}
	p.routes.rebuild()
	check("asleep", dep.ID, false, true)

	if ready, known := (&Proxy{}).ServesNow(dep.ID); ready || known {
		t.Errorf("no route table: (%v, %v)", ready, known)
	}
}
