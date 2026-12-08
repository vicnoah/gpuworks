package extmodule

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// activeOf is the deployment's instances that fill a replica.
func activeOf(t *testing.T, e *testenv.Env, depID uint) []store.Instance {
	t.Helper()
	insts, err := e.Store().InstancesForDeployment(depID)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Instance
	for _, inst := range insts {
		if planning.InstanceActive(inst.State) {
			out = append(out, inst)
		}
	}
	return out
}

func runningOf(t *testing.T, e *testenv.Env, depID uint, skip string) store.Instance {
	t.Helper()
	var found store.Instance
	e.Eventually(t, 45*time.Second, func() bool {
		for _, inst := range activeOf(t, e, depID) {
			if inst.UUID != skip && inst.State == proto.InstRunning {
				found = inst
				return true
			}
		}
		return false
	})
	return found
}

func deployOn(t *testing.T, e *testenv.Env, model *store.Model, name string, fields map[string]any) uint {
	t.Helper()
	req := map[string]any{"model_id": model.ID, "served_name": name, "replicas": 1, "quick_params": map[string]any{"max_model_len": 256}}
	for k, v := range fields {
		req[k] = v
	}
	body, _ := json.Marshal(req)
	resp, err := e.API(t).PostJSON("/api/v1/deployments", body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create %s = %d %s", name, resp.StatusCode, data)
	}
	var dep struct {
		ID uint `json:"id"`
	}
	if err := json.Unmarshal(data, &dep); err != nil {
		t.Fatal(err)
	}
	return dep.ID
}

// A scheduling hold keeps what a node runs, and that includes recovering it:
// a replica pinned to a held node whose engine exits is recreated on that
// node. Anything else stays new scheduling, which the hold refuses: a replica
// added to the pinned deployment does not start, and a replica that cannot
// come back on its own node (its node is gone) does not move to another held
// node. On a real server with fake agents.
//
//	go test ./internal/testenv/extmodule -run TestAHeldNodeRecoversItsReplicasInPlace
func TestAHeldNodeRecoversItsReplicasInPlace(t *testing.T) {
	holder := &fakeHolder{}
	mod := &fakeModule{name: "fake", holder: holder}
	e := testenv.NewWithExtensions(t, app.Extensions{Modules: []app.Module{mod}}, nil)
	e.SetControllerRetryPolicy(100*time.Millisecond, 3)
	agents := map[string]*testenv.Node{}
	for _, name := range []string{"recover-a", "recover-b"} {
		agents[name] = e.AddNode(name, testenv.WithGPUs(2, testenv.GPUSpec{Model: "A100", VRAMMB: 24576}), testenv.WithDriverName("docker"))
		e.WaitNodeOnline(t, name)
		e.WaitNodeGPUs(t, name, 2)
	}
	nodes, err := e.Store().ListNodes()
	if err != nil || len(nodes) != 2 {
		t.Fatalf("nodes = %+v, %v", nodes, err)
	}
	byName := map[string]store.Node{}
	for _, n := range nodes {
		byName[n.Name] = n
	}
	model, err := e.Store().UpsertModel(&store.Model{Source: "huggingface", SourceID: "zstackai/qwen3-4b-fake", Revision: "main", Name: "qwen3-4b-fake", Arch: "Qwen3ForCausalLM", WeightBytes: 1 << 30,
		Meta: `{"model_type":"qwen3","architectures":["Qwen3ForCausalLM"],"num_hidden_layers":1,"hidden_size":256,"num_attention_heads":8,"num_key_value_heads":8,"max_position_embeddings":2048}`})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if _, err := e.Store().UpsertModelFile(&store.ModelFile{ModelID: model.ID, NodeID: n.ID, State: proto.MFPresent, Path: testenv.ModelDir(t, "recover")}); err != nil {
			t.Fatal(err)
		}
	}
	home := byName["recover-a"]
	pinned := deployOn(t, e, model, "pinned", map[string]any{"node_uuid": home.UUID, "placement_mode": "manual"})
	free := deployOn(t, e, model, "free", map[string]any{"placement_mode": "auto"})
	first := runningOf(t, e, pinned, "")
	freeFirst := runningOf(t, e, free, "")

	holder.on.Store(true)
	mod.host.ReapplySchedulingHolds()
	e.Eventually(t, 5*time.Second, func() bool {
		for _, n := range nodes {
			if s, by := schedulingOf(t, e, n.UUID); s != store.NodeCordoned || by != "fakehold" {
				return false
			}
		}
		return true
	})

	// The pinned replica's engine exits: it comes back on its held node.
	agents["recover-a"].Driver.Exit("gpuworks-"+first.UUID[:12], 1)
	again := runningOf(t, e, pinned, first.UUID)
	if again.NodeID != home.ID {
		t.Fatalf("the recovered replica runs on node %d, want its own %d", again.NodeID, home.ID)
	}
	if again.GPUIndexes != first.GPUIndexes {
		t.Fatalf("recovered on cards %s, want its own %s", again.GPUIndexes, first.GPUIndexes)
	}

	// A replica added to it is new scheduling: the held node refuses it.
	resp, err := e.API(t).Do(mustPut(t, e, fmt.Sprintf("/api/v1/deployments/%d/replicas", pinned), `{"replicas":2}`))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("scale-up = %d %s", resp.StatusCode, data)
	}

	// The other deployment's replica loses its node and its instance: it
	// would have to start on another node, which is held.
	lost := ""
	for name, n := range byName {
		if n.ID == freeFirst.NodeID {
			lost = name
		}
	}
	e.StopNode(t, lost)
	if err := e.Store().SetInstanceFailed(freeFirst.UUID, proto.RuntimeFailure{Code: proto.ErrorContainerDisappeared}, "container disappeared while running"); err != nil {
		t.Fatal(err)
	}

	time.Sleep(3 * time.Second)
	if got := activeOf(t, e, pinned); len(got) != 1 || got[0].UUID != again.UUID {
		t.Fatalf("the pinned deployment runs %+v, want only its recovered replica", got)
	}
	if got := activeOf(t, e, free); len(got) != 0 {
		t.Fatalf("a replica that had to move started on a held node: %+v", got)
	}
}

func mustPut(t *testing.T, e *testenv.Env, path, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, e.URL()+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	return req
}
