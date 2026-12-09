package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The upkeep writes are a closed list (ADR 0091, amendment of 2026-12-04):
// these routes and no other, served while read-only and refused while
// locked. The growth on the same resources stays a change.
func TestUpkeepWritesAreTheDecidedOnes(t *testing.T) {
	var got []string
	for key := range platformUpkeepWrites {
		got = append(got, key)
	}
	slices.Sort(got)
	want := []string{
		"DELETE /api/v1/apikeys/{prefix}",
		"DELETE /api/v1/deployments/{id}/wake-waiting",
		"DELETE /api/v1/pull/proxies/{id}",
		"DELETE /api/v1/pull/source-rules/{id}",
		"PATCH /api/v1/branding",
		"PATCH /api/v1/security/settings",
		"PATCH /api/v1/storages/settings",
		"POST /api/v1/apikeys",
		"POST /api/v1/deployments/{id}/wake",
		"POST /api/v1/deployments/{id}/wake-on-request",
		"POST /api/v1/instances/{uuid}/wake",
		"POST /api/v1/pull/proxies",
		"POST /api/v1/pull/source-rules",
		"POST /api/v1/pull/source-rules/test",
		"POST /api/v1/telemetry/export/test",
		"PUT /api/v1/apikeys/{prefix}/priority",
		"PUT /api/v1/apikeys/{prefix}/scope",
		"PUT /api/v1/data-retention",
		"PUT /api/v1/mcp/settings",
		"PUT /api/v1/pull/proxies/order",
		"PUT /api/v1/pull/proxies/{id}",
		"PUT /api/v1/pull/source-rules/order",
		"PUT /api/v1/pull/source-rules/{id}",
		"PUT /api/v1/settings/{key}",
		"PUT /api/v1/telemetry/export",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("upkeep writes = %q, want %q: a change to this list is a decision (ADR 0091)", got, want)
	}
	for _, key := range want {
		if _, reducing := platformReducingWrites[key]; reducing {
			t.Errorf("%s is both a reducing and an upkeep write", key)
		}
		method, pattern, _ := strings.Cut(key, " ")
		class, classified := classifyPlatformRoute(method, pattern, pattern, "")
		if !classified || class != platformUpkeep {
			t.Errorf("%s is class %d, classified %t; want upkeep", key, class, classified)
		}
		if !class.allows(featuregate.ReadOnly) {
			t.Errorf("%s is refused while read-only", key)
		}
		for _, access := range []featuregate.Access{featuregate.Locked, featuregate.Hidden} {
			if class.allows(access) {
				t.Errorf("%s is served under %s", key, access)
			}
		}
	}
	for _, key := range []string{
		"POST /api/v1/deployments",
		"POST /api/v1/deployments/{id}/start",
		"POST /api/v1/deployments/{id}/restart",
		"POST /api/v1/deployments/{id}/sleep",
		"POST /api/v1/instances/{uuid}/sleep",
		"PUT /api/v1/deployments/{id}/pd",
		"POST /api/v1/nodes",
		"POST /api/v1/nodes/install",
		"POST /api/v1/deployments/preflight",
		"POST /api/v1/storages/probe",
	} {
		method, pattern, _ := strings.Cut(key, " ")
		if class, _ := classifyPlatformRoute(method, pattern, pattern, ""); class != platformChange {
			t.Errorf("%s is class %d, want change", key, class)
		}
	}
}

// upkeepRig is a server limited to read-only with an administrator, a node
// with one card, a sleepable deployment whose one replica sleeps on it, and
// a deployment of one replica to scale.
type upkeepRig struct {
	*tokenRig
	limiter *switchLimiter
	sleepy  uint
	scaled  uint
}

func newUpkeepRig(t *testing.T) *upkeepRig {
	t.Helper()
	limiter := newSwitchLimiter(featuregate.ReadOnly)
	rig := newTokenRig(t, func(d *Deps) { d.Extensions = ExtensionDeps{Platform: limiter} })
	t.Cleanup(func() { _ = rig.st.Close() })
	if _, err := rig.st.RegisterNode("n1", store.HashToken("token"), "n1"); err != nil {
		t.Fatal(err)
	}
	ok := true
	if err := rig.st.UpdateNodeStatus("n1", proto.NodeStatus{GPUProbeOK: &ok, Sys: proto.SysInfo{RuntimeDriver: "docker"},
		GPUs: []proto.GPUInfo{{Index: 0, UUID: "GPU-n1-a", Vendor: "nvidia", PCIeBDF: "0000:3f:00.0", MemoryTotalBytes: 24 << 30, Healthy: true}}}); err != nil {
		t.Fatal(err)
	}
	node, err := rig.st.NodeByUUID("n1")
	if err != nil {
		t.Fatal(err)
	}
	sleepy, err := createDeployment(rig.st, &store.Deployment{Name: "sleepy", ServedName: "sleepy", Engine: "vllm", ModelID: 1, Sleepable: true,
		State: store.DeployActive, NodeID: node.ID, Replicas: 1})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(proto.InstanceDesiredState{UUID: "s-0", DesiredState: "running", Sleepable: true, APIPort: 8000})
	if _, err := rig.st.CreateInstance(&store.Instance{UUID: "s-0", DeploymentID: sleepy.ID, NodeID: node.ID, State: proto.InstRunning,
		GPUIndexes: "[0]", APIPort: 8000, DesiredStateJSON: string(raw)}); err != nil {
		t.Fatal(err)
	}
	scaled, err := createDeployment(rig.st, &store.Deployment{Name: "scaled", ServedName: "scaled", State: store.DeployActive, NodeID: node.ID, Replicas: 1})
	if err != nil {
		t.Fatal(err)
	}
	r := &upkeepRig{tokenRig: rig, limiter: limiter, sleepy: sleepy.ID, scaled: scaled.ID}
	// The replica is put to sleep while nothing limits the server, as an
	// operator or a schedule did before the limit.
	limiter.set(PlatformLimit{Access: featuregate.Full})
	if rec := r.do(r.session, http.MethodPost, r.deployment(r.sleepy)+"/sleep?wake_on_request=false", ""); rec.Code != http.StatusOK {
		t.Fatalf("sleep = %d %s", rec.Code, rec.Body.String())
	}
	if err := rig.st.UpdateInstanceStatus(proto.InstanceStatus{UUID: "s-0", State: proto.InstRunning, SleepLevel: 1, Phase: proto.PhaseSleep}); err != nil {
		t.Fatal(err)
	}
	limiter.set(PlatformLimit{Access: featuregate.ReadOnly})
	return r
}

func (r *upkeepRig) deployment(id uint) string { return fmt.Sprintf("/api/v1/deployments/%d", id) }

// sleepIntentOf is the sleep level the instance's desired state asks for.
func (r *upkeepRig) sleepIntentOf(uuid string) int {
	r.t.Helper()
	inst, err := r.st.InstanceByUUID(uuid)
	if err != nil {
		r.t.Fatal(err)
	}
	var spec proto.InstanceDesiredState
	if err := json.Unmarshal([]byte(inst.DesiredStateJSON), &spec); err != nil {
		r.t.Fatal(err)
	}
	return spec.DesiredSleep
}

// upkeepCalls are one call per upkeep route, to targets that do not exist
// or with bodies the handler validates: each reaches its handler when the
// limit serves it, and the handler's own answer is never the limit's code.
func upkeepCalls(r *upkeepRig) []struct{ method, path, body string } {
	dep := r.deployment(9999)
	return []struct{ method, path, body string }{
		{http.MethodPost, dep + "/wake", ""},
		{http.MethodPost, "/api/v1/instances/none/wake", ""},
		{http.MethodPost, dep + "/wake-on-request", ""},
		{http.MethodDelete, dep + "/wake-waiting", ""},
		{http.MethodPut, "/api/v1/settings/orphan_cleanup", `false`},
		{http.MethodPatch, "/api/v1/security/settings", `{}`},
		{http.MethodPatch, "/api/v1/branding", `{}`},
		{http.MethodPut, "/api/v1/data-retention", `{}`},
		{http.MethodPut, "/api/v1/telemetry/export", `{}`},
		{http.MethodPost, "/api/v1/telemetry/export/test", `{}`},
		{http.MethodPut, "/api/v1/mcp/settings", `{"enabled":false}`},
		{http.MethodPatch, "/api/v1/storages/settings", `{}`},
		{http.MethodPost, "/api/v1/pull/source-rules", `{}`},
		{http.MethodPut, "/api/v1/pull/source-rules/order", `{}`},
		{http.MethodPut, "/api/v1/pull/source-rules/9999", `{}`},
		{http.MethodDelete, "/api/v1/pull/source-rules/9999", ""},
		{http.MethodPost, "/api/v1/pull/source-rules/test", `{}`},
		{http.MethodPost, "/api/v1/pull/proxies", `{}`},
		{http.MethodPut, "/api/v1/pull/proxies/order", `{}`},
		{http.MethodPut, "/api/v1/pull/proxies/9999", `{}`},
		{http.MethodDelete, "/api/v1/pull/proxies/9999", ""},
		{http.MethodPost, "/api/v1/apikeys", `{}`},
		{http.MethodDelete, "/api/v1/apikeys/gwk_none", ""},
		{http.MethodPut, "/api/v1/apikeys/gwk_none/scope", `{}`},
		{http.MethodPut, "/api/v1/apikeys/gwk_none/priority", `{}`},
	}
}

// limitCode is the product code of a refusal body, empty for none.
func limitCode(body []byte) string {
	var out struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &out)
	return out.Code
}

// While read-only every upkeep write reaches its handler, and waking,
// saving a setting and creating an API key take effect; a new deployment, a
// new node and a scale-up are refused with the limit's code. While locked
// every upkeep write is refused and nothing changes, and the reducing
// writes stay served (ADR 0091).
func TestUpkeepWritesOnTheWireUnderALimit(t *testing.T) {
	r := newUpkeepRig(t)
	calls := upkeepCalls(r)
	if len(calls) != len(platformUpkeepWrites) {
		t.Fatalf("%d calls for %d upkeep writes: call each one", len(calls), len(platformUpkeepWrites))
	}
	growth := []struct{ name, method, path, body string }{
		{"a new deployment", http.MethodPost, "/api/v1/deployments", `{"model_id":1,"node_uuid":"n1"}`},
		{"a new node", http.MethodPost, "/api/v1/nodes", `{"name":"new"}`},
		{"a scale-up", http.MethodPut, r.deployment(r.scaled) + "/replicas", `{"replicas":2}`},
		{"a start", http.MethodPost, r.deployment(r.scaled) + "/start", ""},
		// A sleep order changes what runs and was not decided to be served
		// under a limit; only its wake is upkeep.
		{"a sleep", http.MethodPost, r.deployment(r.sleepy) + "/sleep", ""},
	}
	refused := func(state string, code string, method, path, body string) {
		t.Helper()
		rec := r.do(r.session, method, path, body)
		if rec.Code != http.StatusForbidden || limitCode(rec.Body.Bytes()) != code {
			t.Errorf("%s: %s %s %s = %d %s, want 403 %s", state, method, path, body, rec.Code, rec.Body.String(), code)
		}
	}

	// Locked: every upkeep write is refused, nothing changes, and a
	// reduction is still served.
	r.limiter.set(PlatformLimit{Access: featuregate.Locked})
	for _, c := range calls {
		refused("locked", messages.ErrorPlatformLocked, c.method, c.path, c.body)
	}
	refused("locked", messages.ErrorPlatformLocked, http.MethodPost, r.deployment(r.sleepy)+"/wake", "")
	refused("locked", messages.ErrorPlatformLocked, http.MethodPost, "/api/v1/apikeys", `{"name":"locked-key"}`)
	refused("locked", messages.ErrorPlatformLocked, http.MethodPut, "/api/v1/settings/orphan_cleanup", `true`)
	for _, g := range growth {
		refused("locked "+g.name, messages.ErrorPlatformLocked, g.method, g.path, g.body)
	}
	if got := r.sleepIntentOf("s-0"); got != 1 {
		t.Fatalf("locked: sleep intent = %d after a refused wake, want 1", got)
	}
	if keys, err := r.st.InTenant(store.DefaultTenantID).ListAPIKeys(); err != nil || len(keys) != 0 {
		t.Fatalf("locked: api keys = %+v, %v; want none", keys, err)
	}
	if v := r.st.GetSetting(store.SettingOrphanCleanup); v == "true" {
		t.Fatal("locked: a refused setting write was stored")
	}
	if rec := r.do(r.session, http.MethodPost, r.deployment(r.scaled)+"/stop", ""); rec.Code != http.StatusOK {
		t.Fatalf("locked: a stop = %d %s, want it served", rec.Code, rec.Body.String())
	}
	if rec := r.do(r.session, http.MethodPost, r.deployment(r.scaled)+"/start", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("locked: a start after the stop = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// Read-only: every upkeep write reaches its handler.
	r.limiter.set(PlatformLimit{Access: featuregate.ReadOnly})
	for _, c := range calls {
		rec := r.do(r.session, c.method, c.path, c.body)
		if limitCode(rec.Body.Bytes()) == messages.ErrorPlatformReadOnly {
			t.Errorf("read-only: %s %s %s = %d %s, want it served", c.method, c.path, c.body, rec.Code, rec.Body.String())
		}
	}
	for _, g := range growth {
		refused("read-only "+g.name, messages.ErrorPlatformReadOnly, g.method, g.path, g.body)
	}
	if got := mustDeployment(t, r.st, r.scaled).Replicas; got != 1 {
		t.Fatalf("read-only: replicas = %d after a refused scale-up, want 1", got)
	}

	// The wake takes effect: the replica's desired state asks it awake.
	if rec := r.do(r.session, http.MethodPost, r.deployment(r.sleepy)+"/wake", ""); rec.Code != http.StatusOK {
		t.Fatalf("read-only: wake = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if got := r.sleepIntentOf("s-0"); got != 0 {
		t.Fatalf("read-only: sleep intent after the wake = %d, want 0", got)
	}
	// A setting is stored.
	if rec := r.do(r.session, http.MethodPut, "/api/v1/settings/orphan_cleanup", `true`); rec.Code != http.StatusOK {
		t.Fatalf("read-only: setting = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if v := r.st.GetSetting(store.SettingOrphanCleanup); v != "true" {
		t.Fatalf("read-only: orphan_cleanup = %q, want true", v)
	}
	// An API key is created.
	rec := r.do(r.session, http.MethodPost, "/api/v1/apikeys", `{"name":"read-only-key"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("read-only: api key = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if keys, err := r.st.InTenant(store.DefaultTenantID).ListAPIKeys(); err != nil || len(keys) != 1 || keys[0].Name != "read-only-key" {
		t.Fatalf("read-only: api keys = %+v, %v; want the one created", keys, err)
	}

	// Without a session an upkeep write is told what an unlimited server
	// tells it, under either limit.
	for _, access := range []featuregate.Access{featuregate.ReadOnly, featuregate.Locked} {
		r.limiter.set(PlatformLimit{Access: access})
		for _, c := range calls {
			if rec := r.do("", c.method, c.path, c.body); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s: anonymous %s %s = %d %s, want 401", access, c.method, c.path, rec.Code, rec.Body.String())
			}
		}
	}
}
