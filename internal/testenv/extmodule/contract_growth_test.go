package extmodule

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// While an extension refuses growth (api.PlatformLimit.Growth with Access
// Full, ADR 0131) the server refuses, with the extension's code, what
// brings a node in, creates a deployment or places replicas or cards anew,
// and serves everything else: a shrink, a configuration change, an edit
// that places nothing new, the data plane. Nothing a refused write asked
// for is stored. Once the extension lifts it the same growth is served.
//
// An extension that refuses growth relies on this closed list; it is the
// one platform_limit_growth.go names.
//
//	go test ./internal/testenv/extmodule -run '^TestGrowthWritesAreRefusedWhileGrowthIsRefused$' -count=1 -v
func TestGrowthWritesAreRefusedWhileGrowthIsRefused(t *testing.T) {
	limiter := newFakeLimiter(featuregate.Full)
	e := testenv.NewWithExtensions(t, app.Extensions{Modules: []app.Module{&fakeModule{name: "fake", limiter: limiter}}}, nil)
	client := e.API(t)
	st := e.Store()
	f := newReducingFixture(t, e, "growth")
	sleeping := newUpkeepFixture(t, e, client, "growth-upkeep")
	nodesBefore, err := st.ListNodes()
	if err != nil {
		t.Fatal(err)
	}
	notice := messages.NewProductError("FAKE_OVER_QUOTA", "over the capacity", map[string]any{"over": 2})
	limiter.set(api.PlatformLimit{Access: featuregate.Full, Growth: notice})
	deployment := func(id uint) string { return fmt.Sprintf("/api/v1/deployments/%d", id) }
	refused := func(method, path, body string) {
		t.Helper()
		status, out := send(t, client, method, path, body)
		if code, params := productError(out); status != http.StatusForbidden || code != "FAKE_OVER_QUOTA" || params["over"] != float64(2) {
			t.Fatalf("%s %s %s = %d %s, want 403 FAKE_OVER_QUOTA", method, path, body, status, out)
		}
	}
	served := func(method, path, body string, want int) []byte {
		t.Helper()
		status, out := send(t, client, method, path, body)
		if status != want {
			t.Fatalf("%s %s %s = %d %s, want %d", method, path, body, status, out, want)
		}
		return out
	}

	// Growth is refused and nothing is stored.
	refused(http.MethodPost, "/api/v1/deployments", `{"model_id":1,"node_uuid":"`+f.node+`"}`)
	refused(http.MethodPost, "/api/v1/nodes", `{"name":"growth-new"}`)
	refused(http.MethodPut, deployment(f.scaled)+"/replicas", `{"replicas":4}`)
	refused(http.MethodPut, deployment(f.scaled)+"/replicas", `{"replicas":3}`)
	refused(http.MethodPost, deployment(f.doomed)+"/restart", "")
	refused(http.MethodPost, deployment(f.doomed)+"/clone", `{}`)
	refused(http.MethodGet, "/kube/manifest.yaml?token=none", "")
	refused(http.MethodPut, "/api/v1/nodes/"+f.node+"/scheduling", `{"scheduling":"schedulable"}`)
	if nodes, err := st.ListNodes(); err != nil || len(nodes) != len(nodesBefore) {
		t.Fatalf("nodes = %d %v after a refused add, want %d", len(nodes), err, len(nodesBefore))
	}
	if d, err := st.GetDeployment(f.scaled); err != nil || d.Replicas != 3 {
		t.Fatalf("replicas after a refused scale-up = %+v, %v; want 3", d, err)
	}

	// An edit is judged against what is stored: one that only writes
	// configuration is stored, one that asks for more replicas is
	// refused (an apply that places the replicas again is refused the same
	// way, planning.EditGrows).
	var draft struct {
		Deployment map[string]any `json:"deployment"`
		Revision   string         `json:"revision"`
	}
	if err := json.Unmarshal(served(http.MethodGet, deployment(f.scaled)+"/draft", "", http.StatusOK), &draft); err != nil {
		t.Fatal(err)
	}
	edit := func(change func(map[string]any), apply string) string {
		next := map[string]any{}
		for k, v := range draft.Deployment {
			next[k] = v
		}
		change(next)
		raw, _ := json.Marshal(map[string]any{"deployment": next, "base_revision": draft.Revision, "apply": apply})
		return string(raw)
	}
	refused(http.MethodPut, deployment(f.scaled), edit(func(d map[string]any) { d["replicas"] = 5 }, "none"))
	served(http.MethodPut, deployment(f.scaled), edit(func(d map[string]any) { d["start_timeout_sec"] = 900 }, "none"), http.StatusOK)
	if d, err := st.GetDeployment(f.scaled); err != nil || d.StartTimeoutSec != 900 || d.Replicas != 3 {
		t.Fatalf("after the edits = %+v, %v; want start_timeout_sec 900 and 3 replicas", d, err)
	}

	// What is not growth is served and stored.
	served(http.MethodPut, deployment(f.scaled)+"/routing", `{"routing_policy":"least_request"}`, http.StatusOK)
	served(http.MethodPut, deployment(f.scaled)+"/replicas", `{"replicas":2}`, http.StatusOK)
	served(http.MethodPut, "/api/v1/nodes/"+f.node+"/scheduling", `{"scheduling":"cordoned"}`, http.StatusOK)
	served(http.MethodPost, deployment(f.doomed)+"/stop", "", http.StatusOK)
	// A stopped deployment has no instance left: starting it places all.
	refused(http.MethodPost, deployment(f.doomed)+"/start", "")
	served(http.MethodDelete, deployment(f.doomed), "", http.StatusAccepted)
	// A sleeping replica keeps its cards: waking it on them is no growth.
	served(http.MethodPost, deployment(sleeping.sleepy)+"/wake", "", http.StatusOK)
	if got := desiredSleep(t, st, sleeping.sleeper); got != 0 {
		t.Fatalf("desired sleep after the wake = %d, want 0", got)
	}
	// Writes that are not about nodes or instances.
	served(http.MethodPost, "/api/v1/models", `{"source":"huggingface","source_id":"Acme/Growth","name":"Acme/Growth","revision":"0123456789abcdef0123456789abcdef01234567","browser_metadata":true}`, http.StatusCreated)
	served(http.MethodPut, "/api/v1/settings/orphan_cleanup", `true`, http.StatusOK)
	served(http.MethodPost, "/api/v1/apikeys", `{"name":"growth-key"}`, http.StatusCreated)
	if st.GetSetting(store.SettingOrphanCleanup) != "true" {
		t.Fatal("the setting was not stored")
	}
	if models, err := st.ListModels(); err != nil || !slices.ContainsFunc(models, func(m store.Model) bool { return m.SourceID == "Acme/Growth" }) {
		t.Fatalf("models = %v %v: the registered one is missing", len(models), err)
	}
	if d, err := st.GetDeployment(f.scaled); err != nil || d.Replicas != 2 || d.RoutingPolicy != "least_request" {
		t.Fatalf("after the served writes = %+v, %v", d, err)
	}
	// The data plane is served: the model list answers as unlimited.
	if status, out := send(t, client, http.MethodGet, "/v1/models", ""); status == http.StatusForbidden {
		t.Fatalf("GET /v1/models = %d %s while growth is refused", status, out)
	}
	// An anonymous growth is told to sign in first.
	anonymous := &testenv.APIClient{Client: &http.Client{}, BaseURL: e.URL()}
	if status, out := send(t, anonymous, http.MethodPost, "/api/v1/nodes", `{"name":"growth-anon"}`); status != http.StatusUnauthorized {
		t.Fatalf("an anonymous node add = %d %s, want 401", status, out)
	}

	// Lifted, the same growth is served.
	limiter.set(api.PlatformLimit{Access: featuregate.Full})
	served(http.MethodPut, deployment(f.scaled)+"/replicas", `{"replicas":3}`, http.StatusOK)
	if d, err := st.GetDeployment(f.scaled); err != nil || d.Replicas != 3 {
		t.Fatalf("replicas after the lift = %+v, %v; want 3", d, err)
	}
}
