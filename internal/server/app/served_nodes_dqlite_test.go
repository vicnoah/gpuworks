//go:build linux && dqlite

package app_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentapp "gpuworks.ai/gpuworks/internal/agent/app"
	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// servedNode is a node's agent, the production agent with the test
// runtime and cards. It runs from start to the end of the test whatever
// the members do, and dials the one server address it was given.
type servedNode struct {
	uuid, token string
	driver      *testenv.FakeDriver
	state       string
	ran         *runs
}

func addServedNode(t *testing.T, m *servedMember, name string, cards int) *servedNode {
	t.Helper()
	var created struct {
		Node  struct{ UUID string } `json:"node"`
		Token string                `json:"token"`
	}
	m.must(t, http.MethodPost, "/api/v1/nodes", map[string]any{"name": name, "server_url": m.base()}, &created)
	gpus := make([]proto.GPUInfo, cards)
	for i := range gpus {
		gpus[i] = proto.GPUInfo{Index: i, UUID: fmt.Sprintf("GPU-%s-%d", name, i), Name: "A100", MemoryTotalBytes: 24576 << 20, Vendor: "nvidia", Healthy: true}
	}
	n := &servedNode{uuid: created.Node.UUID, token: created.Token, driver: testenv.NewFakeDriver(runtime.DriverDocker), state: filepath.Join(t.TempDir(), name)}
	n.ran = countRuns(n.driver)
	inventory := proto.NetInventory{Interfaces: []proto.NetInterface{{Name: "fake0", State: "up", Addrs: []string{"127.0.0.1/24"}}}, RDMAPorts: []proto.RDMAPort{}, Management: &proto.ManagementAddress{Interface: "fake0", IP: "127.0.0.1"}}
	agent := agentapp.New(agentapp.Config{
		NodeLogs:  agentapp.NoNodeLogs,
		ServerURL: m.base(), Token: n.token, StateDir: n.state, Driver: n.driver, ForceDriver: runtime.DriverDocker,
		Prober: testenv.NewFakeProber(gpus), DataLane: true,
		NetworkInterfaceResolver: func(string) (string, error) { return "fake0", nil },
		NetworkInventory:         func() proto.NetInventory { return inventory },
		HostSystemUUID:           func() string { return "served-" + name },
	}, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = agent.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Minute):
			t.Errorf("node %s's agent did not stop within a minute", name)
		}
		n.driver.CloseAll()
	})
	return n
}

// online reports whether m lists the node online.
func (m *servedMember) online(t *testing.T, node string) bool {
	t.Helper()
	status, body := m.call(t, http.MethodGet, "/api/v1/nodes/"+node, nil)
	var detail struct {
		State string `json:"state"`
	}
	return status == http.StatusOK && json.Unmarshal(body, &detail) == nil && detail.State == store.NodeStateOnline
}

// localModel registers a model directory on node, as an operator does.
func (m *servedMember) localModel(t *testing.T, node *servedNode, name string) uint {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{
		"config.json":       `{"model_type":"qwen3","architectures":["Qwen3ForCausalLM"],"num_hidden_layers":1,"hidden_size":256,"num_attention_heads":8,"num_key_value_heads":8,"max_position_embeddings":2048}`,
		"model.safetensors": "fixture",
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var model struct {
		ID uint `json:"id"`
	}
	m.must(t, http.MethodPost, "/api/v1/models/local", map[string]any{"node_uuid": node.uuid, "path": dir, "name": name}, &model)
	return model.ID
}

func (m *servedMember) deploy(t *testing.T, node *servedNode, name string) uint {
	t.Helper()
	var created struct {
		ID uint `json:"id"`
	}
	m.must(t, http.MethodPost, "/api/v1/deployments", map[string]any{"model_id": m.localModel(t, node, name), "node_uuid": node.uuid, "served_name": name, "quick_params": map[string]any{"max_model_len": 512}}, &created)
	return created.ID
}

type servedInstance struct {
	UUID         string `json:"uuid"`
	DeploymentID uint   `json:"deployment_id"`
	State        string `json:"state"`
	ContainerID  string `json:"container_id"`
	// What the server says of a failed instance.
	Message string          `json:"message"`
	Failure json.RawMessage `json:"runtime_failure"`
}

func (m *servedMember) instances(t *testing.T, deployment uint) []servedInstance {
	t.Helper()
	var list []servedInstance
	servedEventually(t, "the instance list on "+m.name, 30*time.Second, func() bool {
		var ok bool
		list, ok = m.tryInstances(t)
		return ok
	})
	return mineOf(list, deployment)
}

// tryInstances reads the instance list, and says whether the member
// answered with it.
func (m *servedMember) tryInstances(t *testing.T) ([]servedInstance, bool) {
	t.Helper()
	var list struct {
		Items []servedInstance `json:"items"`
	}
	status, answer := m.call(t, http.MethodGet, "/api/v1/instances", nil)
	if status != http.StatusOK || json.Unmarshal(answer, &list) != nil {
		t.Logf("GET /api/v1/instances on %s: %d %s", m.name, status, answer)
		return nil, false
	}
	return list.Items, true
}

func mineOf(items []servedInstance, deployment uint) []servedInstance {
	var mine []servedInstance
	for _, instance := range items {
		if instance.DeploymentID == deployment {
			mine = append(mine, instance)
		}
	}
	return mine
}

// awaitRunning returns the deployment's instances once exactly want of them
// run with a container. A failed instance fails the test with the server's
// reason and the instance's events. A poll the member does not answer is a
// poll that saw nothing yet (tryInstances logs it).
func (m *servedMember) awaitRunning(t *testing.T, deployment uint, want int) []servedInstance {
	t.Helper()
	var instances []servedInstance
	defer func() {
		if t.Failed() {
			_, body := m.call(t, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d", deployment), nil)
			t.Logf("deployment %d last seen with instances %+v; deployment %s", deployment, instances, body)
		}
	}()
	servedEventually(t, fmt.Sprintf("deployment %d running %d instances on %s", deployment, want, m.name), 2*time.Minute, func() bool {
		items, ok := m.tryInstances(t)
		if !ok {
			return false
		}
		instances = mineOf(items, deployment)
		for _, instance := range instances {
			if instance.State == proto.InstFailed {
				// A replica of this fixture has no reason to fail: say
				// why it did and stop.
				_, events := m.call(t, http.MethodGet, "/api/v1/instances/"+instance.UUID+"/events", nil)
				t.Fatalf("deployment %d instance %s failed: message %q, runtime_failure %s; events %s", deployment, instance.UUID, instance.Message, instance.Failure, events)
			}
		}
		if len(instances) != want {
			return false
		}
		for _, instance := range instances {
			if instance.State != proto.InstRunning || instance.ContainerID == "" {
				return false
			}
		}
		return true
	})
	return instances
}

func containerOf(uuid string) string { return "gpuworks-" + uuid[:12] }

// runs counts the containers a node's runtime started, by name.
type runs struct {
	mu    sync.Mutex
	count map[string]int
}

func countRuns(driver *testenv.FakeDriver) *runs {
	r := &runs{count: map[string]int{}}
	driver.AfterRun(func(spec runtime.WorkloadSpec) {
		r.mu.Lock()
		r.count[spec.Name]++
		r.mu.Unlock()
	})
	return r
}

func (r *runs) of(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count[name]
}

// retried does send again while m answers a closed member's 503 with
// Retry-After, for up to a minute, as call does, and records each refusal.
func (m *servedMember) retried(t *testing.T, what string, do func() (*http.Response, error)) (*http.Response, error) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		response, err := do()
		if err != nil || response.StatusCode != http.StatusServiceUnavailable {
			return response, err
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		m.noteRefusal(response, body)
		t.Logf("%s at %s: 503 Retry-After %q refusal %q %s", what, time.Now().Format("15:04:05.000"), response.Header.Get("Retry-After"), response.Header.Get(proto.RefusalHeader), body)
		if response.Header.Get("Retry-After") == "" || time.Now().After(deadline) {
			response.Body = io.NopCloser(bytes.NewReader(body))
			return response, nil
		}
		time.Sleep(time.Second)
	}
}

// openStream opens a streaming GET on m and reports on the returned channel
// when the stream ends.
func (m *servedMember) openStream(t *testing.T, path string) <-chan struct{} {
	t.Helper()
	response, err := m.retried(t, "GET "+path+" on "+m.name, func() (*http.Response, error) {
		request, _ := http.NewRequest(http.MethodGet, m.base()+path, nil)
		request.Header.Set("Authorization", "Bearer "+m.login(t))
		return http.DefaultClient.Do(request)
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		t.Fatalf("GET %s on %s: %d %s", path, m.name, response.StatusCode, body)
	}
	ended := make(chan struct{})
	go func() {
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, bufio.NewReader(response.Body))
		close(ended)
	}()
	return ended
}

// readSome opens a streaming GET on m and returns once it carried a byte.
func (m *servedMember) readSome(t *testing.T, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	response, err := m.retried(t, "GET "+path+" on "+m.name, func() (*http.Response, error) {
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, m.base()+path, nil)
		request.Header.Set("Authorization", "Bearer "+m.login(t))
		return http.DefaultClient.Do(request)
	})
	if err != nil {
		t.Fatalf("GET %s on %s: %v", path, m.name, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("GET %s on %s: %d %s", path, m.name, response.StatusCode, body)
	}
	if _, err := response.Body.Read(make([]byte, 1)); err != nil {
		t.Fatalf("GET %s on %s carried nothing: %v", path, m.name, err)
	}
}

func (m *servedMember) chat(t *testing.T, key, model string) int {
	t.Helper()
	response, err := m.retried(t, "chat on "+m.name, func() (*http.Response, error) {
		request, _ := http.NewRequest(http.MethodPost, m.base()+"/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`))
		request.Header.Set("Authorization", "Bearer "+key)
		request.Header.Set("Content-Type", "application/json")
		return (&http.Client{Timeout: 30 * time.Second}).Do(request)
	})
	if err != nil {
		return 0
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	return response.StatusCode
}
