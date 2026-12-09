//go:build multiproc

package l2

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/testenv/apiwire"
)

// TestProcessTwoNodeDeploymentServesAndRebuildsWhenItsWorkerDies is
// l2-fake-engine-two-node-group: a real server and two real agents, each
// with the recording runtime starting the fake engine for its rank. A vLLM
// deployment over both nodes (nnodes 2, pp 2) runs its head on one node and
// its headless worker on the other; the two engines rendezvous over TCP on
// the deployment's master address and port, and the head serves only once
// the worker has joined. Then:
//
//   - the gateway lists the served name and answers a chat through the head;
//   - the worker's engine is killed: the head loses its group and exits, the
//     platform fails the generation (its leader attempt failed with a coded
//     reason naming the failed rank, or the head's own exit whose evidence
//     names the lost worker) and starts a new one on the same two nodes, whose
//     engines form a new group and serve the same name through the gateway.
//
// Each agent reports its own address through a fake network inventory, so
// the two nodes, though on one host, have distinct management addresses and
// the worker dials the head's.
//
//	go test -tags=multiproc -run TestProcessTwoNodeDeploymentServesAndRebuildsWhenItsWorkerDies -count=1 -timeout 15m ./test/l2/
func TestProcessTwoNodeDeploymentServesAndRebuildsWhenItsWorkerDies(t *testing.T) {
	if runtime.GOOS != "linux" {
		// The two nodes' addresses are 127.0.0.2 and 127.0.0.3, which only
		// Linux routes to loopback without configuration.
		if os.Getenv("GPUWORKS_TEST_STRICT") == "1" {
			t.Fatalf("the two-node process case needs Linux loopback addresses, got %s", runtime.GOOS)
		}
		t.Skipf("the two-node process case needs Linux loopback addresses, got %s", runtime.GOOS)
	}
	ensureEmbeddedAgentFor(t, runtime.GOARCH)
	serverBin := buildBinary(t, "./cmd/gpuworks")
	agentBin := buildBinary(t, "./cmd/gpuworks-agent")
	engineBin := buildBinary(t, "./test/fake-engine")
	port := freePort(t)
	base := "http://127.0.0.1:" + port
	serverLogPath := filepath.Join(t.TempDir(), "server.log")
	serverLog, err := os.Create(serverLogPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverLog.Close() })
	server := serverCommand(t, "multiproc-password", serverBin, "serve", "--addr", "127.0.0.1:"+port, "--data", t.TempDir())
	server.Stdout, server.Stderr = serverLog, serverLog
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopProcess(server) })
	waitHTTP(t, base+"/api/v1/healthz", serverHealthTimeout, func(r *http.Response) bool { return r.StatusCode == http.StatusUnauthorized }, serverLogPath)
	token := login(t, base)

	modelDir := filepath.Join(t.TempDir(), "two-node-model")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killEnginesOf(modelDir) })
	_ = os.WriteFile(filepath.Join(modelDir, "config.json"),
		[]byte(`{"model_type":"qwen3","architectures":["Qwen3ForCausalLM"],"num_hidden_layers":2,"hidden_size":256,"num_attention_heads":8,"num_key_value_heads":8,"max_position_embeddings":2048}`), 0o644)
	_ = os.WriteFile(filepath.Join(modelDir, "model.safetensors"), []byte("fixture"), 0o644)

	type rankNode struct {
		node      processNode
		address   string
		recordDir string
	}
	var ranks []rankNode
	var modelID uint
	for i, address := range []string{"127.0.0.2", "127.0.0.3"} {
		name := fmt.Sprintf("two-node-rank-%d", i)
		seed, nodeToken := createNode(t, base, token, name)
		dir := t.TempDir()
		inventory := fmt.Sprintf(`{"interfaces":[{"name":"lo","state":"up","addrs":["%s/8"]}],"rdma_ports":[],"management":{"interface":"lo","ip":"%s"}}`, address, address)
		if err := os.WriteFile(filepath.Join(dir, "network.json"), []byte(inventory), 0o600); err != nil {
			t.Fatal(err)
		}
		agent := exec.Command(agentBin, "run", "--server", base, "--token", nodeToken, "--state", filepath.Join(dir, "state"))
		agent.Env = append(os.Environ(),
			"GPUWORKS_FAKE_GPU=A100x1,81920",
			"GPUWORKS_FAKE_RUNTIME_RECORD="+filepath.Join(dir, "workload.json"),
			"GPUWORKS_FAKE_RUNTIME_ENGINE="+engineBin,
			"GPUWORKS_FAKE_NETWORK="+filepath.Join(dir, "network.json"),
			"GPUWORKS_LOG_LEVEL=warn")
		agentLog, err := os.Create(filepath.Join(dir, "agent.log"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = agentLog.Close() })
		agent.Stdout, agent.Stderr = agentLog, agentLog
		if err := agent.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopProcess(agent) })
		node := waitNode(t, base, token, func(n processNode) bool { return n.UUID == seed.UUID && n.State == "online" && n.GPUCount == 1 })
		body, _ := json.Marshal(map[string]any{"node_uuid": node.UUID, "path": modelDir, "name": "two-node-model", "source_id": "two-node-model"})
		resp, data := authedDo(t, http.MethodPost, base, token, "/api/v1/models/local", body)
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
			t.Fatalf("register local model on %s status=%d body=%s", name, resp.StatusCode, data)
		}
		var model struct {
			ID uint `json:"id"`
		}
		_ = json.Unmarshal(data, &model)
		if modelID != 0 && model.ID != modelID {
			t.Fatalf("the model registered as two models: %d and %d", modelID, model.ID)
		}
		modelID = model.ID
		ranks = append(ranks, rankNode{node: node, address: address, recordDir: dir})
	}
	t.Cleanup(func() {
		if t.Failed() {
			for _, r := range ranks {
				for _, name := range []string{"agent.log"} {
					data, _ := os.ReadFile(filepath.Join(r.recordDir, name))
					t.Logf("%s %s:\n%s", r.node.UUID, name, tailLines(string(data), 40))
				}
				logs, _ := filepath.Glob(filepath.Join(r.recordDir, "engine-*.log"))
				for _, path := range logs {
					data, _ := os.ReadFile(path)
					t.Logf("%s %s:\n%s", r.node.UUID, filepath.Base(path), tailLines(string(data), 20))
				}
			}
		}
	})

	masterPort, err := strconv.Atoi(freePort(t))
	if err != nil {
		t.Fatal(err)
	}
	const served = "two-node-group"
	body, _ := json.Marshal(map[string]any{
		"model_id": modelID, "node_uuid": ranks[0].node.UUID,
		"node_uuids":  []string{ranks[0].node.UUID, ranks[1].node.UUID},
		"served_name": served, "engine": "vllm", "image": "gpuworks/fake-engine:test",
		"nnodes": 2, "master_port": masterPort,
		"placement":    map[string]any{"tp": 1, "pp": 2},
		"quick_params": map[string]any{"max_model_len": 512},
	})
	resp, data := authedDo(t, http.MethodPost, base, token, "/api/v1/deployments", body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create two-node deployment status=%d body=%s", resp.StatusCode, data)
	}
	var dep struct {
		ID uint `json:"id"`
	}
	if err := json.Unmarshal(data, &dep); err != nil || dep.ID == 0 {
		t.Fatalf("create two-node deployment body=%s", data)
	}

	first := waitGeneration(t, base, token, dep.ID, nil)
	head, worker := first[0], first[1]
	if head.NodeUUID != ranks[0].node.UUID || worker.NodeUUID != ranks[1].node.UUID || !worker.Headless || head.Headless {
		t.Fatalf("generation = %+v, want the head on %s and the headless worker on %s", first, ranks[0].node.UUID, ranks[1].node.UUID)
	}
	if !argvHasPair(head.Argv, "--master-addr", ranks[0].address) || !argvHasPair(worker.Argv, "--master-addr", ranks[0].address) ||
		!argvHasPair(worker.Argv, "--master-port", strconv.Itoa(masterPort)) {
		t.Fatalf("the ranks do not rendezvous at %s:%d: head %v worker %v", ranks[0].address, masterPort, head.Argv, worker.Argv)
	}

	_, keyData := authedDo(t, http.MethodPost, base, token, "/api/v1/apikeys", []byte(`{"name":"two-node"}`))
	var key struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(keyData, &key); err != nil || key.Key == "" {
		t.Fatalf("api key: %s", keyData)
	}
	chatUntilAnswered(t, base, key.Key, served, time.Minute)

	// The worker's engine dies; its container exits with it.
	killed := killEngine(t, modelDir, "--headless")
	t.Logf("killed the worker's engine (pid %d)", killed)

	failedHead := waitInstanceDetail(t, base, token, head.UUID, 3*time.Minute, func(in instanceDetail) bool { return in.State == "failed" })
	if failedHead.RuntimeFailure == nil || failedHead.RuntimeFailure.Code == "" {
		t.Fatalf("the failed generation's leader has no coded reason: %+v", failedHead)
	}
	// Whichever exit the platform sees first ends the generation: the
	// worker's (a rank failure naming rank 1) or the head's own, whose
	// evidence is the engine saying which rank it lost.
	_, ranked := failedHead.RuntimeFailure.Params["rank"]
	evidence := fmt.Sprint(failedHead.RuntimeFailure.Params["evidence"])
	if !ranked && !strings.Contains(evidence, "lost node rank 1") {
		t.Fatalf("the failed generation names neither the rank nor the lost worker: %+v", failedHead.RuntimeFailure)
	}
	t.Logf("generation failed: %s %v %q", failedHead.RuntimeFailure.Code, failedHead.RuntimeFailure.Params, failedHead.Message)

	second := waitGeneration(t, base, token, dep.ID, map[string]bool{head.UUID: true, worker.UUID: true})
	if second[0].NodeUUID != ranks[0].node.UUID || second[1].NodeUUID != ranks[1].node.UUID {
		t.Fatalf("the new generation = %+v, want it on the same two nodes", second)
	}
	chatUntilAnswered(t, base, key.Key, served, time.Minute)
}

// instanceDetail is the part of an instance the case reads.
type instanceDetail struct {
	UUID           string   `json:"uuid"`
	DeploymentID   uint     `json:"deployment_id"`
	NodeUUID       string   `json:"node_uuid"`
	State          string   `json:"state"`
	Message        string   `json:"message"`
	NodeRank       int      `json:"node_rank"`
	Headless       bool     `json:"headless"`
	Argv           []string `json:"argv"`
	RuntimeFailure *struct {
		Code   string         `json:"code"`
		Params map[string]any `json:"params"`
	} `json:"runtime_failure"`
}

// waitGeneration waits until the deployment has a running rank 0 and rank 1
// that are not among skip, and returns them in rank order.
func waitGeneration(t *testing.T, base, token string, deploymentID uint, skip map[string]bool) [2]instanceDetail {
	t.Helper()
	deadline := time.Now().Add(instanceRunningDeadline)
	var last []instanceDetail
	for time.Now().Before(deadline) {
		resp, data := authedDo(t, http.MethodGet, base, token, "/api/v1/instances", nil)
		if resp.StatusCode == http.StatusOK {
			last = nil
			if err := apiwire.UnmarshalList(data, &last); err != nil {
				t.Fatal(err)
			}
			var found [2]*instanceDetail
			for i := range last {
				in := &last[i]
				if in.DeploymentID == deploymentID && in.State == "running" && !skip[in.UUID] && in.NodeRank >= 0 && in.NodeRank < 2 {
					found[in.NodeRank] = in
				}
			}
			if found[0] != nil && found[1] != nil {
				return [2]instanceDetail{*found[0], *found[1]}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("deployment %d never ran a whole two-node generation; instances: %+v", deploymentID, last)
	return [2]instanceDetail{}
}

func waitInstanceDetail(t *testing.T, base, token, uuid string, within time.Duration, done func(instanceDetail) bool) instanceDetail {
	t.Helper()
	deadline := time.Now().Add(within)
	var last instanceDetail
	for time.Now().Before(deadline) {
		resp, data := authedDo(t, http.MethodGet, base, token, "/api/v1/instances/"+uuid, nil)
		if resp.StatusCode == http.StatusOK {
			if err := json.Unmarshal(data, &last); err != nil {
				t.Fatal(err)
			}
			if done(last) {
				return last
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("instance %s: condition not met within %s; last %+v", uuid, within, last)
	return last
}

func chatUntilAnswered(t *testing.T, base, key, model string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	var status int
	var body string
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodPost, base+"/v1/chat/completions",
			bytes.NewBufferString(`{"model":"`+model+`","messages":[{"role":"user","content":"hello"}]}`))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := processHTTPClient.Do(req)
		if err == nil {
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			status, body = resp.StatusCode, string(raw)
			if status == http.StatusOK && strings.Contains(body, `"choices"`) {
				return
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("chat %s through the gateway: last %d %s", model, status, body)
}

// killEngine kills the fake engine of this case whose command line holds
// marker, and returns its pid.
func killEngine(t *testing.T, modelDir, marker string) int {
	t.Helper()
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil || !bytes.Contains(cmdline, []byte(modelDir)) || !bytes.Contains(cmdline, []byte("fake-engine")) ||
			!bytes.Contains(cmdline, append([]byte(marker), 0)) {
			continue
		}
		process, err := os.FindProcess(pid)
		if err != nil {
			t.Fatal(err)
		}
		if err := process.Kill(); err != nil {
			t.Fatal(err)
		}
		return pid
	}
	t.Fatalf("no fake engine of %s with %s is running", modelDir, marker)
	return 0
}

func argvHasPair(argv []string, flag, value string) bool {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == flag && argv[i+1] == value {
			return true
		}
	}
	return false
}
