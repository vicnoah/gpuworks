package extmodule

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
	fakehandler "gpuworks.ai/gpuworks/test/fake-engine/handler"
)

// A held node that node replacement moves a rank back to keeps its work
// until the rank starts there again, which a hold does not stop. The
// follower node of a two-node replica is lost; past the reconnect grace and
// the replacement wait the controller moves its rank to a spare node, where
// the generation does not get to run; the lost node comes back held, and
// the controller moves the rank back. The node's old follower row goes, and
// the unit cannot start again until the moved generation's leader leaves
// the lead node, so for a while the returning node holds no instance of the
// replica and no failed attempt is left to recover; NodeFleetWork still
// reads one recoverable instance on it (store.RecoveryRule.Returned), and no
// store.NodeWorkChanged is announced for it, until the unit starts there.
// On a real server with fake agents.
//
//	go test ./internal/testenv/extmodule -run TestAHeldNodeKeepsItsWorkWhileAUnitMovedBackToItMayStart -v
func TestAHeldNodeKeepsItsWorkWhileAUnitMovedBackToItMayStart(t *testing.T) {
	holder := &fakeHolder{}
	mod := &fakeModule{name: "fake", holder: holder}
	e := testenv.NewWithExtensions(t, app.Extensions{Modules: []app.Module{mod}}, nil)
	e.SetControllerOfflineGrace(time.Second)
	agents := map[string]*testenv.Node{}
	for _, name := range []string{"returned-lead", "returned-follow", "returned-spare"} {
		agents[name] = e.AddNode(name, testenv.WithGPUs(1, testenv.GPUSpec{Model: "A100", VRAMMB: 24576}), testenv.WithDriverName("docker"))
		e.WaitNodeOnline(t, name)
		e.WaitNodeGPUs(t, name, 1)
	}
	nodes, err := e.Store().ListNodes()
	if err != nil || len(nodes) != 3 {
		t.Fatalf("nodes = %+v, %v", nodes, err)
	}
	byName := map[string]store.Node{}
	for _, n := range nodes {
		byName[n.Name] = n
	}
	lead, follow, spare := byName["returned-lead"], byName["returned-follow"], byName["returned-spare"]
	model, err := e.Store().UpsertModel(&store.Model{Source: "huggingface", SourceID: "zstackai/qwen3-4b-fake", Revision: "main", Name: "qwen3-4b-fake", Arch: "Qwen3ForCausalLM", WeightBytes: 1 << 30,
		Meta: `{"model_type":"qwen3","architectures":["Qwen3ForCausalLM"],"num_hidden_layers":1,"hidden_size":256,"num_attention_heads":8,"num_key_value_heads":8,"max_position_embeddings":2048}`})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if _, err := e.Store().UpsertModelFile(&store.ModelFile{ModelID: model.ID, NodeID: n.ID, State: proto.MFPresent, Path: testenv.ModelDir(t, "returned-work")}); err != nil {
			t.Fatal(err)
		}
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
			if w.ID == follow.ID {
				return w
			}
		}
		t.Fatalf("node %d not in the fleet %+v", follow.ID, fleet)
		return store.NodeWork{}
	}
	isWork := func(ev bus.Event) bool {
		c, ok := store.NodeFleetChangeOf(ev)
		return ok && c == (store.NodeFleetChange{NodeID: follow.ID, Kind: store.NodeWorkChanged})
	}
	drain := func() {
		for {
			select {
			case <-sub.C():
			default:
				return
			}
		}
	}
	// Reading the fleet's work arms the watch.
	if w := workOf(); w.Working() {
		t.Fatalf("the follower node runs work before any deployment: %+v", w)
	}
	rows := func(dep uint) []store.Instance {
		t.Helper()
		insts, err := e.Store().InstancesForDeployment(dep)
		if err != nil {
			t.Fatal(err)
		}
		return insts
	}
	brief := func(dep uint) string {
		out := ""
		for _, inst := range rows(dep) {
			out += fmt.Sprintf("[%s node %d %s headless %v rank %d attempt %d] ", inst.UUID[:6], inst.NodeID, inst.State, inst.Headless, inst.NodeRank, inst.DistAttempt)
		}
		return out
	}
	on := func(dep uint, node uint) []store.Instance {
		var out []store.Instance
		for _, inst := range rows(dep) {
			if inst.NodeID == node {
				out = append(out, inst)
			}
		}
		return out
	}

	dep := deployOn(t, e, model, "returned-work", map[string]any{
		"engine": "vllm", "nnodes": 2, "node_uuids": []string{lead.UUID, follow.UUID}, "placement_mode": "manual", "placement": map[string]any{"tp": 2},
	})
	e.Eventually(t, 45*time.Second, func() bool {
		running := 0
		for _, inst := range activeOf(t, e, dep) {
			if inst.State == proto.InstRunning {
				running++
			}
		}
		return running == 2
	})
	if err := e.Store().SetDeploymentNodeReplaceAfter(dep, 2); err != nil {
		t.Fatal(err)
	}

	// From here on an engine the lead node starts does not get healthy, so
	// the generation the move starts there does not run and the move can be
	// undone; and the lead node does not take a container off, so the moved
	// generation's leader keeps the lead node's one card, and the unit
	// cannot start again on the lead and follower nodes until it goes.
	var unhealthy, stuck atomic.Bool
	leadDriver := agents["returned-lead"].Driver
	leadDriver.SetEngineHandler(func(inst testenv.EngineInstance) http.Handler {
		engine := fakehandler.New(fakehandler.Options{Model: inst.Model})
		gated := unhealthy.Load()
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if gated && unhealthy.Load() && r.URL.Path == "/health" {
				http.Error(w, "the test keeps this engine unhealthy", http.StatusServiceUnavailable)
				return
			}
			engine.ServeHTTP(w, r)
		})
	})
	leadDriver.OnRemove(func(string) (error, bool) {
		if stuck.Load() {
			return errors.New("the test takes no container off the lead node"), true
		}
		return nil, false
	})
	unhealthy.Store(true)

	// The follower node is lost: past the grace its generation fails, and
	// past the replacement wait its rank moves to the spare.
	e.StopNode(t, "returned-follow")
	e.Eventually(t, 30*time.Second, func() bool { return len(on(dep, spare.ID)) > 0 })
	t.Logf("moved: %s", brief(dep))
	if err := e.Store().SetDeploymentNodeReplaceAfter(dep, 600); err != nil {
		t.Fatal(err)
	}

	holder.holdOnly(follow.UUID)
	holder.on.Store(true)
	mod.host.ReapplySchedulingHolds()
	e.Eventually(t, 5*time.Second, func() bool {
		s, by := schedulingOf(t, e, follow.UUID)
		return s == store.NodeCordoned && by == "fakehold"
	})
	if w := workOf(); !w.Working() {
		t.Fatalf("the lost follower node reads no work before it returns: %+v", w)
	}
	drain()

	// The follower node comes back held: the move is undone, its old
	// follower row goes, and the moved generation's leader stays on the
	// lead node, removing.
	stuck.Store(true)
	e.StartNode(t, "returned-follow")
	e.WaitNodeOnline(t, "returned-follow")
	listsFollow := func() bool {
		row, err := e.Store().GetDeployment(dep)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(row.NodeIDList(), follow.ID) && !slices.Contains(row.NodeIDList(), spare.ID)
	}
	// The moved generation: its leader removing on the lead node, perhaps
	// its follower still on the spare; nothing on the follower node.
	waiting := func() bool {
		leaderRemoving := false
		for _, inst := range rows(dep) {
			switch {
			case inst.NodeID == follow.ID:
				return false
			case inst.NodeID == lead.ID && !inst.Headless:
				if inst.State != proto.InstRemoving {
					return false
				}
				leaderRemoving = true
			}
		}
		return leaderRemoving
	}
	if !e.EventuallyNoFail(30*time.Second, func() bool {
		return listsFollow() && waiting()
	}) {
		row, _ := e.Store().GetDeployment(dep)
		events, _ := e.Store().DeploymentEvents(dep, 200)
		codes := ""
		for _, ev := range events {
			codes += ev.Code + " " + ev.Data + "\n"
		}
		t.Fatalf("not moved back: lists %v, %s; work %+v\nevents:\n%s", row.NodeIDList(), brief(dep), workOf(), codes)
	}
	t.Logf("moved back: %s", brief(dep))
	for range 3 {
		w := workOf()
		if !waiting() {
			t.Fatalf("the unit moved back started before the old leader left: %s", brief(dep))
		}
		if w.ActiveInstances != 0 || w.RecoverableInstances != 1 || !w.Working() {
			t.Fatalf("the returning held node reads active %d, recoverable %d, working %v; want 0 and 1 (%s)", w.ActiveInstances, w.RecoverableInstances, w.Working(), brief(dep))
		}
		time.Sleep(store.NodeWorkFloor)
	}
	for {
		select {
		case ev := <-sub.C():
			if isWork(ev) {
				t.Fatal("the returning held node was announced while a unit moved back to it waits to start")
			}
			continue
		default:
		}
		break
	}
	if s, by := schedulingOf(t, e, follow.UUID); s != store.NodeCordoned || by != "fakehold" {
		t.Fatalf("the returning node scheduling = %s by %q, want held", s, by)
	}

	// The lead node takes the old leader off and its engines get healthy:
	// the unit starts on the held node it was moved back to.
	stuck.Store(false)
	unhealthy.Store(false)
	e.Eventually(t, 60*time.Second, func() bool {
		for _, inst := range on(dep, follow.ID) {
			if inst.State == proto.InstRunning {
				return true
			}
		}
		return false
	})
	// Once the unit runs there the controller forgets the move: the node's
	// work is its running instance only.
	if !e.EventuallyNoFail(30*time.Second, func() bool {
		w := workOf()
		return w.ActiveInstances == 1 && w.RecoverableInstances == 0
	}) {
		t.Fatalf("the held node after the unit started reads %+v", workOf())
	}
}
