package deploy

import (
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// A graceful stop of the server, as for an upgrade or a restart, writes
// nothing to the nodes its agents were connected to (GWKS-744): the node
// stays online in the database, so while no process holds its session the
// deployment of a running instance on it keeps reading running (ADR 0074,
// 2026-12-04 amendment) instead of offline. The restarted server gets the
// agent back, with its containers.
func TestAGracefulServerStopLeavesNodesOnlineAndDeploymentsRunning(t *testing.T) {
	driver := testenv.NewFakeDriver("docker")
	env, _, depID := lifecycleEnvIn(t, testenv.NewOnDisk(t), driver)
	instances := waitRunning(t, env, depID, 2, nil)

	env.StopServer(t)
	// Run returns only after every session's store work is done
	// (Hub.StopSessions), so what the stop wrote is in the database now.
	nodes, err := env.Store().ListNodes()
	if err != nil || len(nodes) != 1 {
		t.Fatalf("nodes after the stop = %+v, err %v", nodes, err)
	}
	node := nodes[0]
	if node.State != store.NodeStateOnline {
		t.Fatalf("the graceful stop wrote the node %s, want it left online", node.State)
	}
	if env.Hub().Online(node.UUID) {
		t.Fatal("the stopped server still holds the node's session")
	}
	dep, err := env.Store().GetDeployment(depID)
	if err != nil {
		t.Fatal(err)
	}
	insts, err := env.Store().InstancesForDeployment(depID)
	if err != nil {
		t.Fatal(err)
	}
	// The rows a request builds, with the session fact of the stopped process.
	rows := deployment.NewStoreRowsWithConnections(env.Store(), nil, env.Hub().Online)
	if got := deployment.State(rows, dep, insts); got != "running" {
		t.Fatalf("deployment state while the agent awaits the restart = %q, want running", got)
	}

	env.RestartServer(t)
	env.WaitNodeOnline(t, "lifecycle-node")
	after := waitRunning(t, env, depID, 2, nil)
	slices.Sort(instances)
	slices.Sort(after)
	if !slices.Equal(instances, after) {
		t.Fatalf("running instances %v before the stop, %v after the restart", instances, after)
	}
}
