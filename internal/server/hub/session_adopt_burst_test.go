package hub

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// adoptBurstPerNode is the running instances each node of the adopt burst
// adopts.
const adoptBurstPerNode = 30

// adoptBurstBudget is how far the console's instance status should fall
// behind a fleet-wide agent restart of 100 nodes × 30 instances. It is not
// met yet (GWKS-257): on the build machine at load 37-43 the burst took
// 3.5, 5.1 and 3.6 s (8.0, 13.3 and 7.2 s before reports that change nothing
// were skipped and observations batched), so the test enforces it only when
// asked to (GPUWORKS_ADOPT_BURST_BUDGET=1) and otherwise logs the time.
const adoptBurstBudget = 2 * time.Second

// adoptBurstFleet is a file store with nodes nodes of adoptBurstPerNode
// running instances each, every node with a current session, and the
// status.instance envelopes each node's agent sends as it adopts them after
// its own restart: for each instance, in order, its runtime observation (no
// state) and its running health result, with what the row already holds.
func adoptBurstFleet(t *testing.T, nodes int) (*store.Store, []*Session, [][]proto.Envelope) {
	t.Helper()
	st, err := store.Open(t.TempDir()+"/adopt-burst.db", bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := New(st, quietLog())
	sessions := make([]*Session, nodes)
	envelopes := make([][]proto.Envelope, nodes)
	now := time.Now()
	paths := []string{"/v1/chat/completions", "/v1/completions", "/v1/models"}
	for n := 0; n < nodes; n++ {
		node := store.Node{UUID: fmt.Sprintf("adopt-node-%d", n), Name: fmt.Sprintf("adopt-node-%d", n)}
		if err := st.DB().Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		dep := store.Deployment{TenantID: store.DefaultTenantID, OwnerAccountID: 1, Name: fmt.Sprintf("adopt-dep-%d", n), State: store.DeployActive}
		if err := st.DB().Create(&dep).Error; err != nil {
			t.Fatal(err)
		}
		s := reportTestSession(h, &node)
		h.sessions[node.UUID] = s
		sessions[n] = s
		for i := 0; i < adoptBurstPerNode; i++ {
			port := 30000 + i
			// The row as the instance's running result before the restart
			// left it.
			served := false
			inst := store.Instance{TenantID: store.DefaultTenantID, UUID: fmt.Sprintf("adopt-%d-%d", n, i), DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning,
				ContainerID: fmt.Sprintf("gpuworks-adopt-%d-%d", n, i), Ports: fmt.Sprintf("[%d]", port), DirectAddr: fmt.Sprintf("127.0.0.1:%d", port),
				TranscriptionServed: &served}
			if err := st.DB().Create(&inst).Error; err != nil {
				t.Fatal(err)
			}
			observation := proto.InstanceRuntimeObservation{Runtime: "docker", Container: proto.RuntimeContainerObservation{
				Status: proto.ObservationObserved, ObservedAtUnixMS: now.UnixMilli(), ContainerID: inst.ContainerID,
				ImageID: fmt.Sprintf("sha256:%064d", n), Entrypoint: []string{"python3", "-m", "vllm.entrypoints.openai.api_server"},
				Cmd: []string{"--port", strconv.Itoa(port)}, Env: map[string]string{"CUDA_VISIBLE_DEVICES": "0"}, NetworkMode: "host",
			}}
			for _, report := range []proto.InstanceStatus{
				{UUID: inst.UUID, RuntimeObservation: &observation},
				{UUID: inst.UUID, State: proto.InstRunning, ContainerID: inst.ContainerID, Ports: []int{port}, DirectAddr: inst.DirectAddr, OpenAPIPaths: &paths},
			} {
				raw, err := json.Marshal(report)
				if err != nil {
					t.Fatal(err)
				}
				envelopes[n] = append(envelopes[n], proto.Envelope{T: proto.TStatusInstance, D: raw})
			}
		}
	}
	return st, sessions, envelopes
}

// adoptBurst delivers every node's envelopes at once, each node from its
// own read loop as a session does, and returns once every report has been
// applied (each session's worker drained), with how long that took.
func adoptBurst(sessions []*Session, envelopes [][]proto.Envelope) time.Duration {
	start := time.Now()
	var wg sync.WaitGroup
	for n, s := range sessions {
		wg.Add(1)
		go func(s *Session, envs []proto.Envelope) {
			defer wg.Done()
			for _, env := range envs {
				s.handle(env)
			}
			q := s.reportQ.Load()
			q.close()
			<-q.done
		}(s, envelopes[n])
	}
	wg.Wait()
	return time.Since(start)
}

// After a fleet-wide agent restart every running instance is reported twice
// as its agent adopts it: its runtime observation, then its health result.
// Each instance ends with its observation and its running result. With
// GPUWORKS_TEST_PERF=1 the fleet is the full 100 nodes × 30 instances and
// the time all of them take to land is logged against adoptBurstBudget;
// with GPUWORKS_ADOPT_BURST_BUDGET=1 as well, a burst over the budget fails.
// Without either a 10-node fleet checks what lands, with no timing;
// GPUWORKS_ADOPT_BURST_NODES sets the node count either way. On a file
// store, on an idle host:
//
//	GPUWORKS_TEST_PERF=1 go test ./internal/server/hub -run TestAnAgentRestartAcrossTheFleetLandsEveryReport -v -count=1
func TestAnAgentRestartAcrossTheFleetLandsEveryReport(t *testing.T) {
	perf := os.Getenv("GPUWORKS_TEST_PERF") == "1"
	nodes := 10
	if perf {
		nodes = 100
	}
	if v, err := strconv.Atoi(os.Getenv("GPUWORKS_ADOPT_BURST_NODES")); err == nil && v > 0 {
		nodes = v
	}
	st, sessions, envelopes := adoptBurstFleet(t, nodes)
	elapsed := adoptBurst(sessions, envelopes)
	reports := 2 * nodes * adoptBurstPerNode
	t.Logf("adopt burst: %d nodes × %d instances, %d reports, all applied in %s (%.0f reports/s)",
		nodes, adoptBurstPerNode, reports, elapsed.Round(time.Millisecond), float64(reports)/elapsed.Seconds())
	var rows []store.Instance
	if err := st.DB().Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != nodes*adoptBurstPerNode {
		t.Fatalf("%d instances, want %d", len(rows), nodes*adoptBurstPerNode)
	}
	for _, row := range rows {
		if row.State != proto.InstRunning || row.RuntimeObservation == "" || row.RuntimeObservationReceivedAt == nil || row.ImageDigestID == "" {
			t.Fatalf("instance %s after the burst: state %s, observation %d bytes, received %v, digest %q",
				row.UUID, row.State, len(row.RuntimeObservation), row.RuntimeObservationReceivedAt, row.ImageDigestID)
		}
	}
	if !perf || nodes != 100 {
		return
	}
	if elapsed <= adoptBurstBudget {
		t.Logf("the adopt burst is within its %s budget", adoptBurstBudget)
		return
	}
	if os.Getenv("GPUWORKS_ADOPT_BURST_BUDGET") != "1" {
		t.Logf("the adopt burst took %s, over its %s budget, which is not enforced yet (GWKS-257)", elapsed.Round(time.Millisecond), adoptBurstBudget)
		return
	}
	t.Fatalf("the adopt burst of %d reports took %s, over its %s budget: the console's status falls that far behind",
		reports, elapsed.Round(time.Millisecond), adoptBurstBudget)
}
