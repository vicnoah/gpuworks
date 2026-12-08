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

// A holder that places the nodes running work first learns which nodes run
// instances from the Host: NodeFleetWork reads each node's hold facts and
// its active instances (every state but stopped and failed, and a failed
// sleep), and, once it has been read, store.NodeFleetTopic announces a node
// whose active instances go from none to some or from some to none as
// store.NodeWorkChanged, coalesced and within a few seconds. A second
// instance, or the end of one of two, is not announced.
//
//	go test ./internal/testenv/extmodule -run TestAHolderLearnsWhichNodesRunInstances -v
func TestAHolderLearnsWhichNodesRunInstances(t *testing.T) {
	mod := &fakeModule{name: "fake", holder: &fakeHolder{}}
	e := testenv.NewWithExtensions(t, app.Extensions{Modules: []app.Module{mod}}, nil)
	n, _, err := e.Store().CreateNodePending("work")
	if err != nil {
		t.Fatal(err)
	}
	reportCards(t, e, n.UUID, 2)
	busy, _, err := e.Store().CreateNodePending("work-busy")
	if err != nil {
		t.Fatal(err)
	}
	// The instances belong to a stopped deployment: the controller recovers
	// none of them, so a failed one leaves its node (a failed replica of an
	// active deployment it may still recover keeps the node busy).
	stopped, err := createDeployment(e.Store(), &store.Deployment{Name: "work", State: store.DeployStopped})
	if err != nil {
		t.Fatal(err)
	}
	place := func(node uint, uuid, state string) {
		t.Helper()
		if _, err := e.Store().CreateInstance(&store.Instance{DeploymentID: stopped.ID, UUID: uuid, NodeID: node, State: state}); err != nil {
			t.Fatal(err)
		}
	}
	// Work placed before the module first reads is in that read.
	place(busy.ID, "busy-asleep-failed", proto.InstFailed)
	if err := e.Store().DB().Model(&store.Instance{}).Where("uuid = ?", "busy-asleep-failed").Update("phase", proto.PhaseSleep).Error; err != nil {
		t.Fatal(err)
	}

	sub := mod.host.Bus().Subscribe(64, store.NodeFleetTopic)
	defer sub.Close()
	active := func() map[uint]int {
		t.Helper()
		fleet, err := mod.host.NodeFleetWork(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		out := map[uint]int{}
		for _, w := range fleet {
			out[w.ID] = w.ActiveInstances
		}
		if len(fleet) != 2 || fleet[0].ID != n.ID || fleet[0].OwnedCards != 2 || fleet[0].UUID != n.UUID {
			t.Fatalf("fleet = %+v", fleet)
		}
		return out
	}
	work := func() store.NodeFleetChange {
		t.Helper()
		for {
			select {
			case ev := <-sub.C():
				c, ok := store.NodeFleetChangeOf(ev)
				if !ok {
					t.Fatalf("unreadable fleet event %+v", ev)
				}
				if c.Kind == store.NodeWorkChanged {
					return c
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no work event")
			}
		}
	}
	quiet := func() {
		t.Helper()
		deadline := time.After(5 * time.Second) // more than two of the watch's floors
		for {
			select {
			case ev := <-sub.C():
				if c, ok := store.NodeFleetChangeOf(ev); ok && c.Kind == store.NodeWorkChanged {
					t.Fatalf("announced without a change between none and some: %+v", c)
				}
			case <-deadline:
				return
			}
		}
	}
	if got := active(); got[n.ID] != 0 || got[busy.ID] != 1 {
		t.Fatalf("active instances before any work = %v", got)
	}

	place(n.ID, "first", proto.InstStarting)
	if c := work(); c != (store.NodeFleetChange{NodeID: n.ID, Kind: store.NodeWorkChanged}) {
		t.Fatalf("first instance: event %+v", c)
	}
	if got := active(); got[n.ID] != 1 {
		t.Fatalf("active instances after the first = %v", got)
	}

	place(n.ID, "second", proto.InstRunning)
	if err := e.Store().SetInstanceState("first", proto.InstStopped, "stopped by the test"); err != nil {
		t.Fatal(err)
	}
	quiet()
	if got := active(); got[n.ID] != 1 {
		t.Fatalf("active instances after one of two stopped = %v", got)
	}

	if err := e.Store().SetInstanceFailed("second", proto.RuntimeFailure{Code: proto.ErrorContainerExited}, "exited"); err != nil {
		t.Fatal(err)
	}
	if c := work(); c != (store.NodeFleetChange{NodeID: n.ID, Kind: store.NodeWorkChanged}) {
		t.Fatalf("last instance ended: event %+v", c)
	}
	if got := active(); got[n.ID] != 0 || got[busy.ID] != 1 {
		t.Fatalf("active instances after the last ended = %v", got)
	}
}
