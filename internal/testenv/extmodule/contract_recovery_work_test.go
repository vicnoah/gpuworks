package extmodule

import (
	"context"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// A held node whose only replica failed keeps its work while the controller
// may still recover the replica in place, which a hold does not stop: from
// the failure until the recovery starts, NodeFleetWork reads no active
// instance and one recoverable instance on it (store.NodeWork.Working), and
// neither the failure nor the recovery is announced as a
// store.NodeWorkChanged, since the node runs work throughout. Once the
// recovery can no longer happen (here the recovered replica fails again and
// spends its unit's retry budget of two attempts) the node reads 0 of both
// and is announced. A holder that keeps a capacity therefore ranks a node
// with active or recoverable instances ahead of an idle one
// (docs/dev/extensions.md, the holders and the node fleet). The retry
// backoff is long enough to read the node between the failure and the
// recovery. On a real server with a fake agent.
//
//	go test ./internal/testenv/extmodule -run TestAHeldNodeKeepsItsWorkWhileItsReplicaMayRecoverInPlace -v
func TestAHeldNodeKeepsItsWorkWhileItsReplicaMayRecoverInPlace(t *testing.T) {
	holder := &fakeHolder{}
	mod := &fakeModule{name: "fake", holder: holder}
	e := testenv.NewWithExtensions(t, app.Extensions{Modules: []app.Module{mod}}, nil)
	e.SetControllerRetryPolicy(20*time.Second, 2)
	agent := e.AddNode("recover-work", testenv.WithGPUs(2, testenv.GPUSpec{Model: "A100", VRAMMB: 24576}), testenv.WithDriverName("docker"))
	e.WaitNodeOnline(t, "recover-work")
	e.WaitNodeGPUs(t, "recover-work", 2)
	nodes, err := e.Store().ListNodes()
	if err != nil || len(nodes) != 1 {
		t.Fatalf("nodes = %+v, %v", nodes, err)
	}
	home := nodes[0]
	model, err := e.Store().UpsertModel(&store.Model{Source: "huggingface", SourceID: "zstackai/qwen3-4b-fake", Revision: "main", Name: "qwen3-4b-fake", Arch: "Qwen3ForCausalLM", WeightBytes: 1 << 30,
		Meta: `{"model_type":"qwen3","architectures":["Qwen3ForCausalLM"],"num_hidden_layers":1,"hidden_size":256,"num_attention_heads":8,"num_key_value_heads":8,"max_position_embeddings":2048}`})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store().UpsertModelFile(&store.ModelFile{ModelID: model.ID, NodeID: home.ID, State: proto.MFPresent, Path: testenv.ModelDir(t, "recover-work")}); err != nil {
		t.Fatal(err)
	}

	sub := mod.host.Bus().Subscribe(64, store.NodeFleetTopic)
	defer sub.Close()
	workOf := func() store.NodeWork {
		t.Helper()
		fleet, err := mod.host.NodeFleetWork(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range fleet {
			if w.ID == home.ID {
				return w
			}
		}
		t.Fatalf("node %d not in the fleet %+v", home.ID, fleet)
		return store.NodeWork{}
	}
	wantWork := func(what string, active, recoverable int) {
		t.Helper()
		if w := workOf(); w.ActiveInstances != active || w.RecoverableInstances != recoverable || w.Working() != (active+recoverable > 0) {
			t.Fatalf("%s: active %d, recoverable %d, working %v; want %d and %d", what, w.ActiveInstances, w.RecoverableInstances, w.Working(), active, recoverable)
		}
	}
	announced := func(what string) {
		t.Helper()
		deadline := time.After(15 * time.Second)
		for {
			select {
			case ev := <-sub.C():
				if c, ok := store.NodeFleetChangeOf(ev); ok && c == (store.NodeFleetChange{NodeID: home.ID, Kind: store.NodeWorkChanged}) {
					return
				}
			case <-deadline:
				t.Fatalf("no work event for %s", what)
			}
		}
	}
	// quiet reads the events of a few of the watch's floors and fails on a
	// work event of the node.
	quiet := func(what string) {
		t.Helper()
		deadline := time.After(2*store.NodeWorkFloor + time.Second)
		for {
			select {
			case ev := <-sub.C():
				if c, ok := store.NodeFleetChangeOf(ev); ok && c == (store.NodeFleetChange{NodeID: home.ID, Kind: store.NodeWorkChanged}) {
					t.Fatalf("%s: the node was announced while it ran work throughout", what)
				}
			case <-deadline:
				return
			}
		}
	}
	failed := func(uuid string) {
		t.Helper()
		e.Eventually(t, 15*time.Second, func() bool {
			inst, err := e.Store().InstanceByUUID(uuid)
			return err == nil && inst.State == proto.InstFailed
		})
	}
	held := func(what string) {
		t.Helper()
		if s, by := schedulingOf(t, e, home.UUID); s != store.NodeCordoned || by != "fakehold" {
			t.Fatalf("%s: node scheduling = %s by %q, want held", what, s, by)
		}
	}
	wantWork("before any deployment", 0, 0)

	pinned := deployOn(t, e, model, "pinned-work", map[string]any{"node_uuid": home.UUID, "placement_mode": "manual"})
	first := runningOf(t, e, pinned, "")
	announced("the first replica")
	holder.on.Store(true)
	mod.host.ReapplySchedulingHolds()
	e.Eventually(t, 5*time.Second, func() bool {
		s, by := schedulingOf(t, e, home.UUID)
		return s == store.NodeCordoned && by == "fakehold"
	})
	wantWork("the held node running its replica", 1, 0)

	agent.Driver.Exit("gpuworks-"+first.UUID[:12], 1)
	failed(first.UUID)
	wantWork("the held node after the failure", 0, 1)
	held("after the failure")

	again := runningOf(t, e, pinned, first.UUID)
	if again.NodeID != home.ID {
		t.Fatalf("the replica was recovered on node %d, want its own %d", again.NodeID, home.ID)
	}
	wantWork("the held node after the recovery", 1, 0)
	held("after the recovery")
	// The watch read the node during the backoff between the failure and
	// the recovery, and reads it again within a floor after the recovery:
	// neither was announced.
	quiet("the failure and the recovery")

	agent.Driver.Exit("gpuworks-"+again.UUID[:12], 1)
	failed(again.UUID)
	wantWork("the held node once its replica spent its retry budget", 0, 0)
	announced("the end of the recovery")
	held("once the recovery can no longer happen")
}
