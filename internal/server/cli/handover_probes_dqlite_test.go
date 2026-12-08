//go:build linux && dqlite && hamatrix

package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/testenv/apiwire"
)

// handoverInstance is an instance as GET /api/v1/instances reports it.
type handoverInstance struct {
	UUID         string `json:"uuid"`
	DeploymentID uint   `json:"deployment_id"`
	NodeUUID     string `json:"node_uuid"`
	State        string `json:"state"`
	ContainerID  string `json:"container_id"`
	SleepLevel   int    `json:"sleep_level"`
	// Message and RuntimeFailure say why an instance failed; they are
	// only reported.
	Message        string          `json:"message"`
	RuntimeFailure json.RawMessage `json:"runtime_failure"`
}

func (c *handoverCluster) instances() ([]handoverInstance, error) {
	var raw json.RawMessage
	if err := c.try(http.MethodGet, "/api/v1/instances", nil, http.StatusOK, &raw); err != nil {
		return nil, err
	}
	var out []handoverInstance
	return out, apiwire.UnmarshalList(raw, &out)
}

// instanceContainers is the prefix the recording runtime gives the
// container of an instance: "recording-" and the agent's container name,
// "gpuworks-" and the first 12 characters of the instance UUID.
const instanceContainers = "recording-gpuworks-"

// containers is every instance container the agents' runtimes run now, by
// the short instance UUID it names, with how many run under that name.
func (c *handoverCluster) containers() map[string]int {
	out := map[string]int{}
	for _, a := range c.agents {
		for _, id := range a.running() {
			short, ok := strings.CutPrefix(id, instanceContainers)
			if !ok || strings.HasPrefix(short, "card-smoke-") {
				continue
			}
			out[short]++
		}
	}
	return out
}

// fleet is what the cluster runs: the instances of each deployment, the
// containers on the agents, and what does not add up between them.
type fleet struct {
	byDeployment map[uint][]handoverInstance
	problems     []string
}

// observe reads the instances and the agents' containers once and reports
// every way they differ from want, the running replicas each deployment
// should have: an instance not running, a deployment with more or fewer
// instances than wanted (a duplicate replica or a missing one), a container
// no instance owns (an orphan), an instance with no container, or one
// container started twice.
func (c *handoverCluster) observe(want map[uint]int) (fleet, error) {
	instances, err := c.instances()
	if err != nil {
		return fleet{}, err
	}
	f := fleet{byDeployment: map[uint][]handoverInstance{}}
	owned := map[string]bool{}
	for _, inst := range instances {
		f.byDeployment[inst.DeploymentID] = append(f.byDeployment[inst.DeploymentID], inst)
		short := inst.UUID
		if len(short) > 12 {
			short = short[:12]
		}
		owned[short] = true
	}
	for id, n := range want {
		got := f.byDeployment[id]
		if len(got) != n {
			f.problems = append(f.problems, fmt.Sprintf("deployment %d has %d instances, want %d", id, len(got), n))
		}
		for _, inst := range got {
			if inst.State != "running" || inst.ContainerID == "" {
				f.problems = append(f.problems, fmt.Sprintf("instance %s of deployment %d is %s (container %q, message %q, runtime failure %s)", inst.UUID, id, inst.State, inst.ContainerID, inst.Message, inst.RuntimeFailure))
			}
		}
	}
	for id, got := range f.byDeployment {
		if _, ok := want[id]; !ok {
			f.problems = append(f.problems, fmt.Sprintf("deployment %d still has %d instances", id, len(got)))
		}
	}
	containers := c.containers()
	for short, n := range containers {
		if !owned[short] {
			f.problems = append(f.problems, fmt.Sprintf("container %s%s belongs to no instance", instanceContainers, short))
		}
		if n > 1 {
			f.problems = append(f.problems, fmt.Sprintf("container %s%s runs %d times", instanceContainers, short, n))
		}
	}
	for _, inst := range instances {
		short := inst.UUID
		if len(short) > 12 {
			short = short[:12]
		}
		if inst.State == "running" && containers[short] == 0 {
			f.problems = append(f.problems, fmt.Sprintf("running instance %s has no container on any agent", inst.UUID))
		}
	}
	slices.Sort(f.problems)
	return f, nil
}

// settled waits until the fleet is what want says, and returns it.
func (c *handoverCluster) settled(t *testing.T, want map[uint]int, bound time.Duration) (fleet, error) {
	t.Helper()
	var f fleet
	var err error
	for deadline := time.Now().Add(bound); ; time.Sleep(time.Second) {
		f, err = c.observe(want)
		if err == nil && len(f.problems) == 0 {
			return f, nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return f, err
			}
			return f, fmt.Errorf("the fleet did not settle within %s: %s", bound, strings.Join(f.problems, "; "))
		}
	}
}

// uuids is the instance UUIDs of deployment id, sorted.
func (f fleet) uuids(id uint) []string {
	var out []string
	for _, inst := range f.byDeployment[id] {
		out = append(out, inst.UUID)
	}
	slices.Sort(out)
	return out
}

// handoverModel registers one model directory on every agent's node and
// returns the model's id.
func (c *handoverCluster) handoverModel(t *testing.T) uint {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "model")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"model_type":"qwen3","architectures":["Qwen3ForCausalLM"],"max_position_embeddings":2048}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model.safetensors"), []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	var id uint
	for _, a := range c.agents {
		var model struct {
			ID uint `json:"id"`
		}
		body := map[string]any{"node_uuid": a.uuid, "path": dir, "name": "handover-model", "source_id": "handover-model"}
		var err error
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
			if err = c.try(http.MethodPost, "/api/v1/models/local", body, 0, &model); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("register the model on %s: %v", a.name, err)
			}
		}
		if id != 0 && model.ID != id {
			t.Fatalf("one model directory registered as models %d and %d", id, model.ID)
		}
		id = model.ID
	}
	return id
}

// deploy creates a one-replica deployment of model with the health check on
// and returns its id.
func (c *handoverCluster) deploy(t *testing.T, model uint, name string) (uint, error) {
	t.Helper()
	var dep struct {
		ID uint `json:"id"`
	}
	on := true
	body := map[string]any{
		"model_id": model, "placement_mode": "auto", "node_uuid": c.agents[0].uuid, "served_name": name, "engine": "vllm",
		"image": "gpuworks/fake-engine:test", "quick_params": map[string]any{"max_model_len": 128}, "health_check": on, "sleepable": true,
	}
	err := c.try(http.MethodPost, "/api/v1/deployments", body, http.StatusCreated, &dep)
	return dep.ID, err
}

// probe is one row's check after a leadership change: nil when the row's
// work went on under the new leader.
type probe struct {
	row   string
	check func(t *testing.T, since time.Time) error
}

// rowProbes are the checks of the rows a scenario can observe from outside
// the cluster, against the long-lived deployment watched. Each leaves the
// fleet as it found it.
func (c *handoverCluster) rowProbes(model, watched uint) []probe {
	return []probe{
		{"C1", func(t *testing.T, since time.Time) error {
			// The deployment that ran before keeps its instance, and a new
			// one is placed, runs and is removed by the new leader.
			before, err := c.settled(t, map[uint]int{watched: 1}, 2*time.Minute)
			if err != nil {
				return err
			}
			id, err := c.deploy(t, model, fmt.Sprintf("handover-%d", time.Now().UnixNano()))
			if err != nil {
				return fmt.Errorf("create a deployment: %w", err)
			}
			if _, err := c.settled(t, map[uint]int{watched: 1, id: 1}, 2*time.Minute); err != nil {
				return fmt.Errorf("the new deployment: %w", err)
			}
			if err := c.try(http.MethodDelete, fmt.Sprintf("/api/v1/deployments/%d", id), nil, 0, nil); err != nil {
				return fmt.Errorf("delete the new deployment: %w", err)
			}
			after, err := c.settled(t, map[uint]int{watched: 1}, 2*time.Minute)
			if err != nil {
				return fmt.Errorf("after deleting the new deployment: %w", err)
			}
			if !slices.Equal(before.uuids(watched), after.uuids(watched)) {
				return fmt.Errorf("the watched deployment's instances changed from %v to %v", before.uuids(watched), after.uuids(watched))
			}
			return nil
		}},
		{"C2", func(t *testing.T, since time.Time) error {
			before, err := c.settled(t, map[uint]int{watched: 1}, 2*time.Minute)
			if err != nil {
				return err
			}
			path := fmt.Sprintf("/api/v1/deployments/%d/replicas", watched)
			if err := c.try(http.MethodPut, path, map[string]any{"replicas": 2}, 0, nil); err != nil {
				return fmt.Errorf("scale to 2: %w", err)
			}
			grown, err := c.settled(t, map[uint]int{watched: 2}, 2*time.Minute)
			if err != nil {
				return fmt.Errorf("scaled to 2: %w", err)
			}
			for _, kept := range before.uuids(watched) {
				if !slices.Contains(grown.uuids(watched), kept) {
					return fmt.Errorf("scaling up replaced instance %s: %v", kept, grown.uuids(watched))
				}
			}
			if err := c.try(http.MethodPut, path, map[string]any{"replicas": 1}, 0, nil); err != nil {
				return fmt.Errorf("scale to 1: %w", err)
			}
			if _, err := c.settled(t, map[uint]int{watched: 1}, 2*time.Minute); err != nil {
				return fmt.Errorf("scaled back to 1: %w", err)
			}
			return nil
		}},
		{"C3", func(t *testing.T, since time.Time) error {
			if _, err := c.settled(t, map[uint]int{watched: 1}, 2*time.Minute); err != nil {
				return err
			}
			if err := c.sleepLevel(watched, "sleep", 1); err != nil {
				return err
			}
			return c.sleepLevel(watched, "wake", 0)
		}},
		{"C11", func(t *testing.T, since time.Time) error {
			// The new leader's health check reports the watched deployment
			// checked after the change; its checks live in the leader's memory.
			var last string
			for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
				var dep struct {
					Health struct {
						Status string `json:"status"`
						Last   *struct {
							AtMS   int64  `json:"at_ms"`
							Status string `json:"status"`
						} `json:"last"`
					} `json:"health"`
				}
				if err := c.try(http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d", watched), nil, http.StatusOK, &dep); err != nil {
					last = err.Error()
					continue
				}
				if dep.Health.Last != nil && dep.Health.Last.AtMS > since.UnixMilli() && dep.Health.Last.Status == "ok" {
					return nil
				}
				last = fmt.Sprintf("status %s, last %+v", dep.Health.Status, dep.Health.Last)
			}
			return fmt.Errorf("no ok health check after the change: %s", last)
		}},
		{"D3", func(t *testing.T, since time.Time) error {
			for _, a := range c.agents {
				var listing struct {
					Total int `json:"total"`
				}
				path := "/api/v1/nodes/" + a.uuid + "/fs?path=" + a.stateDir
				var err error
				for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
					if err = c.try(http.MethodGet, path, nil, http.StatusOK, &listing); err == nil && listing.Total > 0 {
						break
					}
					if time.Now().After(deadline) {
						return fmt.Errorf("list %s's state directory: %v (total %d)", a.name, err, listing.Total)
					}
				}
			}
			return nil
		}},
		{"O4", func(t *testing.T, since time.Time) error {
			// The agents' metric batches keep arriving: some member stores a
			// host sample of each node taken after the change.
			for _, a := range c.agents {
				var newest int64
				for deadline := time.Now().Add(2 * time.Minute); newest <= since.UnixMilli(); time.Sleep(2 * time.Second) {
					newest = c.newestHostSample(a)
					if time.Now().After(deadline) {
						return fmt.Errorf("no host sample of %s after the change (newest %s)", a.name, time.UnixMilli(newest).Format(time.RFC3339))
					}
				}
			}
			return nil
		}},
	}
}

// sleepLevel orders the watched deployment to sleep or wake and waits for
// its instance to reach level.
func (c *handoverCluster) sleepLevel(id uint, action string, level int) error {
	path := fmt.Sprintf("/api/v1/deployments/%d/%s", id, action)
	if err := c.retryUnavailable(http.MethodPost, path, nil, 0, nil, time.Minute); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	var last []handoverInstance
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		instances, err := c.instances()
		if err != nil {
			continue
		}
		last = last[:0]
		done := false
		for _, inst := range instances {
			if inst.DeploymentID == id {
				last = append(last, inst)
				done = inst.SleepLevel == level && inst.State == "running"
			}
		}
		if done && len(last) == 1 {
			return nil
		}
	}
	return fmt.Errorf("%s: the instance did not reach sleep level %d: %+v", action, level, last)
}

// newestHostSample is the time of the newest host memory sample of a's node
// that any live member stores, in Unix milliseconds. Metrics are a member's
// own data, so every member is asked.
func (c *handoverCluster) newestHostSample(a *handoverAgent) int64 {
	var newest int64
	end := time.Now()
	query := fmt.Sprintf("/api/v1/metrics/query?metric=gpuworks_node_mem_used_bytes&start=%d&end=%d&step=5s", end.Add(-5*time.Minute).UnixMilli(), end.Add(time.Minute).UnixMilli())
	for _, m := range c.live() {
		var raw json.RawMessage
		if err := c.tryOn(m, http.MethodGet, query, nil, http.StatusOK, &raw); err != nil {
			continue
		}
		var series []struct {
			Labels map[string]string `json:"labels"`
			Points [][2]float64      `json:"points"`
		}
		if apiwire.UnmarshalList(raw, &series) != nil {
			continue
		}
		for _, s := range series {
			if node := s.Labels["node"]; node != a.uuid && node != a.name {
				continue
			}
			for _, p := range s.Points {
				newest = max(newest, int64(p[0]))
			}
		}
	}
	return newest
}

// createdSince is how many instances deployment id's timeline records
// created after since: a replica created twice shows here even when one of
// the two was removed again before anyone looked.
func (c *handoverCluster) createdSince(id uint, since time.Time) (int, error) {
	var raw json.RawMessage
	if err := c.try(http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/events?limit=200", id), nil, http.StatusOK, &raw); err != nil {
		return 0, err
	}
	var events []struct {
		Code      string    `json:"code"`
		CreatedAt time.Time `json:"created_at"`
	}
	if err := apiwire.UnmarshalCursorPage(raw, &events); err != nil {
		return 0, err
	}
	n := 0
	for _, ev := range events {
		if ev.Code == "INSTANCE_CREATED" && ev.CreatedAt.After(since) {
			n++
		}
	}
	return n, nil
}
