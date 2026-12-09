package extmodule

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// limitModule pushes count limits in process and mounts
// /x/limitmod/mine, which answers the Host's read of the caller's limits.
type limitModule struct{ host *app.Host }

func (m *limitModule) Name() string { return "limitmod" }

func (m *limitModule) Init(_ context.Context, h *app.Host) error {
	m.host = h
	h.MountAPI(limitRoutes{m})
	return h.DeclarePushedState(app.PushedStateDecl{Tables: []string{extapi.KindCountLimits}, Codes: []string{"LIMITMOD_PLAN"}})
}

type limitRoutes struct{ m *limitModule }

func (limitRoutes) Name() string { return "limitmod" }

func (l limitRoutes) Routes(mnt api.Mounter) {
	mnt.Handle(api.RouteSpec{Method: http.MethodGet, Pattern: "/x/limitmod/mine", Action: "limitmod.read", Community: true},
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			limits, err := l.m.host.Limits(r.Context())
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(limits)
		}))
}

func (m *limitModule) push(t *testing.T, rows string) {
	t.Helper()
	tbl, err := extapi.DecodeTable(extapi.KindCountLimits, 1, []byte(rows))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.host.PushState(context.Background(), tbl); err != nil {
		t.Fatalf("push %s: %v", rows, err)
	}
}

// lastRefusal is the code and params of the deployment's latest schedule
// refusal, "" when it has none.
func lastRefusal(t *testing.T, e *testenv.Env, depID uint) (string, map[string]any) {
	t.Helper()
	events, err := e.Store().DeploymentEvents(depID, 50)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Code != store.EventDeploymentUnschedulable {
			continue
		}
		var data struct {
			Scheduler struct {
				Code   string         `json:"code"`
				Params map[string]any `json:"params"`
			} `json:"scheduler"`
		}
		_ = json.Unmarshal([]byte(events[i].Data), &data)
		return data.Scheduler.Code, data.Scheduler.Params
	}
	return "", nil
}

// A compiled module pushes count limits in process. A write past them is
// refused at once with 409 LIMIT_EXCEEDED, its figures and the module's
// notice; a launch past them (replicas the automation raised, which no
// write judged) waits with count_limit_reached and is never written,
// while the replica already running keeps running untouched; raising the
// limit starts the waiting replica. GET /api/v1/limits and the Host's read
// show the same figures, the Host's read only for a request's caller. On a
// real server with a fake agent.
//
//	go test -tags tenantguard ./internal/testenv/extmodule -run TestACompiledModulesCountLimitRefusesNewWorkAndKeepsRunningWork -v
func TestACompiledModulesCountLimitRefusesNewWorkAndKeepsRunningWork(t *testing.T) {
	mod := &limitModule{}
	e := testenv.NewWithExtensions(t, app.Extensions{Modules: []app.Module{mod}}, nil)
	e.AddNode("limited", testenv.WithGPUs(2, testenv.GPUSpec{Model: "A100", VRAMMB: 24576}), testenv.WithDriverName("docker"))
	e.WaitNodeOnline(t, "limited")
	e.WaitNodeGPUs(t, "limited", 2)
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
	if _, err := e.Store().UpsertModelFile(&store.ModelFile{ModelID: model.ID, NodeID: home.ID, State: proto.MFPresent, Path: testenv.ModelDir(t, "limited")}); err != nil {
		t.Fatal(err)
	}
	depID := deployOn(t, e, model, "limited-work", map[string]any{"node_uuid": home.UUID, "placement_mode": "manual"})
	first := runningOf(t, e, depID, "")

	mod.push(t, `{"rows":[{"dimension":"cards","max":1,"notice":{"code":"LIMITMOD_PLAN","params":{"plan":"basic"}},"tenant_id":1}]}`)
	id := strconv.FormatUint(uint64(depID), 10)
	// Until the counter has read the usage after the push, no write is
	// refused (ADR 0102): wait for it to have counted the running replica,
	// then send the write once, as a retried write would already have
	// raised the replicas.
	var status int
	var body []byte
	e.Eventually(t, 10*time.Second, func() bool {
		status, body = send(t, e.API(t), http.MethodGet, "/api/v1/limits", "")
		return status == http.StatusOK && strings.Contains(string(body), `"used":1`)
	})
	status, body = send(t, e.API(t), http.MethodPut, "/api/v1/deployments/"+id+"/replicas", `{"replicas":2}`)
	if status != http.StatusConflict {
		t.Fatalf("scale past the limit = %d %s, want 409", status, body)
	}
	code, params := productError(body)
	if code != messages.ErrorLimitExceeded || params["dimension"] != "cards" || params["level"] != "tenant" || params["limit"] != float64(1) ||
		params["used"] != float64(1) || params["asked"] != float64(1) {
		t.Fatalf("scale refusal = %s %v", code, params)
	}
	if n, _ := params["notice"].(map[string]any); n["code"] != "LIMITMOD_PLAN" {
		t.Fatalf("notice = %v", params["notice"])
	}

	// Replicas raised where no write judges them: the launch waits.
	if err := e.Store().ScaleDeploymentReplicas(depID, 1, 2, nil); err != nil {
		t.Fatal(err)
	}
	e.Eventually(t, 20*time.Second, func() bool {
		code, _ := lastRefusal(t, e, depID)
		return code == "count_limit_reached"
	})
	if _, params := lastRefusal(t, e, depID); params["dimension"] != "cards" || params["used"] != float64(1) || params["asked"] != float64(1) || params["notice"] != nil {
		t.Fatalf("launch refusal params = %v", params)
	}
	active := activeOf(t, e, depID)
	if len(active) != 1 || active[0].UUID != first.UUID || active[0].State != proto.InstRunning {
		t.Fatalf("after the refused launch: %+v, want the first replica alone and running", active)
	}

	// The limits as the console and a module read them.
	status, body = send(t, e.API(t), http.MethodGet, "/api/v1/limits", "")
	if want := `{"limits":[{"dimension":"cards","level":"tenant","limit":1,"used":1,"available":0,"over_by":0,"notice":{"code":"LIMITMOD_PLAN","params":{"plan":"basic"}}}]}`; status != http.StatusOK || strings.TrimSpace(string(body)) != want {
		t.Fatalf("GET /api/v1/limits = %d %s", status, body)
	}
	status, mine := send(t, e.API(t), http.MethodGet, "/api/v1/x/limitmod/mine", "")
	if status != http.StatusOK || !strings.Contains(string(mine), `"used":1`) {
		t.Fatalf("the module's read for the caller = %d %s", status, mine)
	}
	var pe *messages.ProductError
	if _, err := mod.host.Limits(context.Background()); !errors.As(err, &pe) || pe.Code() != messages.ErrorHostReadCallerRequired {
		t.Fatalf("a read with no caller = %v", err)
	}
	page, next, err := mod.host.LimitsAcrossTenants(context.Background(), 0, 10)
	if err != nil || len(page) != 1 || page[0].TenantID != 1 || next != 0 || page[0].Limits[0].Used != 1 {
		t.Fatalf("across tenants = %+v next %d, %v", page, next, err)
	}

	// Lowering the limit below what runs stops nothing.
	mod.push(t, `{"rows":[{"dimension":"cards","max":0,"tenant_id":1}]}`)
	time.Sleep(2 * time.Second)
	if active := activeOf(t, e, depID); len(active) != 1 || active[0].UUID != first.UUID || active[0].State != proto.InstRunning {
		t.Fatalf("under a limit of 0: %+v, want the first replica still running", active)
	}
	// Raising it lets the waiting replica start.
	mod.push(t, `{"rows":[{"dimension":"cards","max":2,"tenant_id":1}]}`)
	runningOf(t, e, depID, first.UUID)
}

// A module's count limits are the server's from its start: a server booted
// over a database holding them has counted the usage when it is built,
// before it serves a request or places a replica, so a read answers at
// once rather than COUNT_LIMITS_NOT_READ, and nothing is judged on an
// empty count.
//
//	go test -tags tenantguard ./internal/testenv/extmodule -run TestCountLimitsAreCountedBeforeARestartedServerServes -v
func TestCountLimitsAreCountedBeforeARestartedServerServes(t *testing.T) {
	dir := t.TempDir()
	boot := func(mod *limitModule) *app.App {
		t.Helper()
		a, err := app.New(app.Config{Addr: "127.0.0.1:0", DataDir: dir, DBPath: filepath.Join(dir, "gpuworks.db"), AdminUser: "admin",
			AdminPassword: testenv.AdminPassword, Extensions: app.Extensions{Modules: []app.Module{mod}},
			PluginRuntime: app.PluginRuntime{TickInterval: 20 * time.Millisecond}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatalf("server: %v", err)
		}
		return a
	}
	first := &limitModule{}
	a := boot(first)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	first.push(t, `{"rows":[{"dimension":"deployments","max":5,"tenant_id":1}]}`)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("first run: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}

	again := &limitModule{}
	b := boot(again)
	t.Cleanup(func() { _ = b.Close() })
	page, next, err := again.host.LimitsAcrossTenants(context.Background(), 0, 10)
	if err != nil || next != 0 || len(page) != 1 || page[0].TenantID != 1 || len(page[0].Limits) != 1 ||
		page[0].Limits[0].Dimension != "deployments" || page[0].Limits[0].Limit != 5 || page[0].Limits[0].Used != 0 {
		t.Fatalf("the restarted server before it runs: %+v next %d, %v; want tenant 1's deployments limit, counted", page, next, err)
	}
}
