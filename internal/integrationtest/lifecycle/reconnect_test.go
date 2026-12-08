package lifecycle

import (
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// A graceful stop leaves the node's row online (GWKS-744, ADR 0074 2026-12-04
// amendment); the restarted server holds the agent's session again.
func TestAgentReconnectsAfterRealServerRestart(t *testing.T) {
	env := testenv.NewOnDisk(t)
	env.AddNode("reconnect-node", testenv.WithGPUs(1, testenv.GPUSpec{Model: "A100", VRAMMB: 24576}), testenv.WithDriverName("docker"))
	env.WaitNodeOnline(t, "reconnect-node")
	before, err := env.Store().ListNodes()
	if err != nil || len(before) != 1 {
		t.Fatalf("nodes before restart=%+v err=%v", before, err)
	}
	uuid := before[0].UUID
	env.StopServer(t)
	if env.Hub().Online(uuid) {
		t.Fatal("the stopped server still holds the node's session")
	}
	env.RestartServer(t)
	env.Eventually(t, 20*time.Second, func() bool {
		nodes, _ := env.Store().ListNodes()
		return len(nodes) == 1 && nodes[0].UUID == uuid && nodes[0].State == store.NodeStateOnline && env.Hub().Online(uuid)
	})
}
