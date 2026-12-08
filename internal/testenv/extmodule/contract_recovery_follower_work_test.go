package extmodule

import (
	"context"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// A held node that runs a follower rank of a two-node replica keeps its work
// while the controller may still recover the replica, which a hold does not
// stop. When the leader fails, the controller withdraws the follower with
// the failed generation, so the follower node holds no instance of the
// replica until the recovery starts the rank there again; NodeFleetWork
// reads one recoverable instance on it (store.NodeWork.Working) all the
// while, and neither the failure nor the recovery is announced as a
// store.NodeWorkChanged for it. Once the recovery can no longer happen (the
// recovered replica fails again and spends its unit's retry budget of two
// attempts) the follower node reads 0 of both and is announced once. A
// holder therefore never reads the follower node of a replica that is about
// to come back as idle (docs/dev/extensions.md, the holders and the node
// fleet). The retry backoff is long enough for the follower to leave and
// the node to be read between the failure and the recovery. On a real
// server with fake agents.
//
//	go test ./internal/testenv/extmodule -run TestAHeldFollowerNodeKeepsItsWorkWhileItsReplicaMayRecover -v
func TestAHeldFollowerNodeKeepsItsWorkWhileItsReplicaMayRecover(t *testing.T) {
	holder := &fakeHolder{}
	mod := &fakeModule{name: "fake", holder: holder}
	e := testenv.NewWithExtensions(t, app.Extensions{Modules: []app.Module{mod}}, nil)
	e.SetControllerRetryPolicy(30*time.Second, 2)
	agents := map[string]*testenv.Node{}
	for _, name := range []string{"follower-work-lead", "follower-work-follow"} {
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
	lead, follow := byName["follower-work-lead"], byName["follower-work-follow"]
	model, err := e.Store().UpsertModel(&store.Model{Source: "huggingface", SourceID: "zstackai/qwen3-4b-fake", Revision: "main", Name: "qwen3-4b-fake", Arch: "Qwen3ForCausalLM", WeightBytes: 1 << 30,
		Meta: `{"model_type":"qwen3","architectures":["Qwen3ForCausalLM"],"num_hidden_layers":1,"hidden_size":256,"num_attention_heads":8,"num_key_value_heads":8,"max_position_embeddings":2048}`})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if _, err := e.Store().UpsertModelFile(&store.ModelFile{ModelID: model.ID, NodeID: n.ID, State: proto.MFPresent, Path: testenv.ModelDir(t, "follower-work")}); err != nil {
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
	wantWork := func(what string, active, recoverable int) {
		t.Helper()
		if w := workOf(); w.ActiveInstances != active || w.RecoverableInstances != recoverable || w.Working() != (active+recoverable > 0) {
			t.Fatalf("%s: the follower node reads active %d, recoverable %d, working %v; want %d and %d", what, w.ActiveInstances, w.RecoverableInstances, w.Working(), active, recoverable)
		}
	}
	isWork := func(ev bus.Event) bool {
		c, ok := store.NodeFleetChangeOf(ev)
		return ok && c == (store.NodeFleetChange{NodeID: follow.ID, Kind: store.NodeWorkChanged})
	}
	// announcedOnce waits for one work event of the follower node and then
	// reads a few of the watch's floors more, failing on a second.
	announcedOnce := func(what string) {
		t.Helper()
		deadline := time.After(15 * time.Second)
		for seen := false; !seen; {
			select {
			case ev := <-sub.C():
				seen = isWork(ev)
			case <-deadline:
				t.Fatalf("no work event of the follower node for %s", what)
			}
		}
		after := time.After(2*store.NodeWorkFloor + time.Second)
		for {
			select {
			case ev := <-sub.C():
				if isWork(ev) {
					t.Fatalf("%s: the follower node was announced twice", what)
				}
			case <-after:
				return
			}
		}
	}
	// quiet reads the events of a few of the watch's floors and fails on a
	// work event of the follower node.
	quiet := func(what string) {
		t.Helper()
		deadline := time.After(2*store.NodeWorkFloor + time.Second)
		for {
			select {
			case ev := <-sub.C():
				if isWork(ev) {
					t.Fatalf("%s: the follower node was announced while its replica could still come back", what)
				}
			case <-deadline:
				return
			}
		}
	}
	// generation is the replica's running leader other than skip, and its
	// running follower, once both run.
	generation := func(depID uint, skip string) (store.Instance, store.Instance) {
		t.Helper()
		var leader, follower store.Instance
		e.Eventually(t, 45*time.Second, func() bool {
			leader, follower = store.Instance{}, store.Instance{}
			for _, inst := range activeOf(t, e, depID) {
				switch {
				case inst.State != proto.InstRunning:
				case inst.Headless:
					follower = inst
				case inst.UUID != skip:
					leader = inst
				}
			}
			return leader.UUID != "" && follower.UUID != "" && follower.DistAttempt == leader.DistAttempt
		})
		return leader, follower
	}
	// withdrawn waits until the failed generation's follower is gone from
	// the follower node: no instance claims its cards any more (a leaving
	// one does until its agent confirms the engine exited).
	withdrawn := func() {
		t.Helper()
		e.Eventually(t, 20*time.Second, func() bool { return workOf().ActiveInstances == 0 })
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
		for _, n := range nodes {
			if s, by := schedulingOf(t, e, n.UUID); s != store.NodeCordoned || by != "fakehold" {
				t.Fatalf("%s: node %s scheduling = %s by %q, want held", what, n.Name, s, by)
			}
		}
	}

	// Reading the fleet's work arms the watch.
	wantWork("before any deployment", 0, 0)

	dep := deployOn(t, e, model, "follower-work", map[string]any{
		"engine": "vllm", "nnodes": 2, "node_uuids": []string{lead.UUID, follow.UUID}, "placement_mode": "manual", "placement": map[string]any{"tp": 2},
	})
	leader, follower := generation(dep, "")
	if leader.NodeID != lead.ID || follower.NodeID != follow.ID {
		t.Fatalf("the replica runs its leader on node %d and its follower on %d, want %d and %d", leader.NodeID, follower.NodeID, lead.ID, follow.ID)
	}
	announcedOnce("the first generation")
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
	wantWork("the held follower node running its rank", 1, 0)

	// The leader's engine exits: the generation fails, and its follower is
	// withdrawn from the held follower node.
	agents["follower-work-lead"].Driver.Exit("gpuworks-"+leader.UUID[:12], 1)
	failed(leader.UUID)
	withdrawn()
	wantWork("the held follower node after its generation failed", 0, 1)
	held("after the failure")

	again, againFollower := generation(dep, leader.UUID)
	if again.NodeID != lead.ID || againFollower.NodeID != follow.ID {
		t.Fatalf("the replica was recovered with its leader on node %d and its follower on %d, want %d and %d", again.NodeID, againFollower.NodeID, lead.ID, follow.ID)
	}
	wantWork("the held follower node after the recovery", 1, 0)
	held("after the recovery")
	// The watch read the follower node during the backoff between the
	// failure and the recovery, and reads it again within a floor after
	// the recovery: neither was announced.
	quiet("the failure and the recovery")

	agents["follower-work-lead"].Driver.Exit("gpuworks-"+again.UUID[:12], 1)
	failed(again.UUID)
	withdrawn()
	wantWork("the held follower node once its replica spent its retry budget", 0, 0)
	announcedOnce("the end of the recovery")
	held("once the recovery can no longer happen")
}
