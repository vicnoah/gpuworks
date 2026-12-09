package extmodule

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// upkeepFixture is what one limited server's upkeep writes act on: a node
// with two cards, a sleepable deployment whose replica sleeps on the first
// card, and a deployment of one replica to scale.
type upkeepFixture struct {
	node           string
	sleeper        string
	sleepy, scaled uint
}

func newUpkeepFixture(t *testing.T, e *testenv.Env, client *testenv.APIClient, name string) upkeepFixture {
	t.Helper()
	st := e.Store()
	node, _, err := st.CreateNodePending(name)
	if err != nil {
		t.Fatal(err)
	}
	reportCards(t, e, node.UUID, 2)
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/" + name, Revision: "main", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	sleepy, err := createDeployment(st, &store.Deployment{ModelID: model.ID, NodeID: node.ID, ServedName: name + "-sleepy", Engine: "vllm",
		Sleepable: true, State: store.DeployActive, Replicas: 1, NNodes: 1})
	if err != nil {
		t.Fatal(err)
	}
	sleeper := name + "-s0"
	raw, _ := json.Marshal(proto.InstanceDesiredState{UUID: sleeper, DesiredState: "running", Sleepable: true, APIPort: 8000})
	if _, err := st.CreateInstance(&store.Instance{UUID: sleeper, DeploymentID: sleepy.ID, NodeID: node.ID, State: proto.InstRunning,
		GPUIndexes: "[0]", APIPort: 8000, DesiredStateJSON: string(raw)}); err != nil {
		t.Fatal(err)
	}
	scaled, err := createDeployment(st, &store.Deployment{ModelID: model.ID, NodeID: node.ID, ServedName: name + "-scaled", Engine: "vllm",
		State: store.DeployActive, Replicas: 1, NNodes: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Put to sleep before the limit, as an operator or a schedule did.
	if status, out := send(t, client, http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/sleep?wake_on_request=false", sleepy.ID), ""); status != http.StatusOK {
		t.Fatalf("sleep = %d %s", status, out)
	}
	if err := st.UpdateInstanceStatus(proto.InstanceStatus{UUID: sleeper, State: proto.InstRunning, SleepLevel: 1, Phase: proto.PhaseSleep}); err != nil {
		t.Fatal(err)
	}
	return upkeepFixture{node: node.UUID, sleeper: sleeper, sleepy: sleepy.ID, scaled: scaled.ID}
}

// desiredSleep is the sleep level an instance's desired state asks for.
func desiredSleep(t *testing.T, st *store.Store, uuid string) int {
	t.Helper()
	inst, err := st.InstanceByUUID(uuid)
	if err != nil {
		t.Fatal(err)
	}
	var spec proto.InstanceDesiredState
	if err := json.Unmarshal([]byte(inst.DesiredStateJSON), &spec); err != nil {
		t.Fatal(err)
	}
	return spec.DesiredSleep
}

// On a server limited to read-only an operator keeps what runs usable:
// waking a sleeping deployment, saving settings and creating, scoping and
// deleting API keys are served and take effect (ADR 0091, amendment of
// 2026-12-04). Creating a deployment, adding a node and scaling up stay
// refused with the limit's code. On a locked server every one of them is
// refused and nothing changes, while the reducing writes stay served.
//
// An extension that limits the server relies on this split; it is the
// closed category platform_limit_upkeep.go names.
func TestUpkeepWritesAreServedWhileReadOnly(t *testing.T) {
	limiter := newFakeLimiter(featuregate.Full)
	e := testenv.NewWithExtensions(t, app.Extensions{Modules: []app.Module{&fakeModule{name: "fake", limiter: limiter}}}, nil)
	client := e.API(t)
	st := e.Store()
	for _, c := range []struct {
		access featuregate.Access
		code   string
		served bool
	}{{featuregate.ReadOnly, messages.ErrorPlatformReadOnly, true}, {featuregate.Locked, messages.ErrorPlatformLocked, false}} {
		t.Run(c.access.String(), func(t *testing.T) {
			limiter.set(api.PlatformLimit{Access: featuregate.Full})
			f := newUpkeepFixture(t, e, client, "upkeep-"+c.access.String())
			keysBefore, err := st.InTenant(store.DefaultTenantID).ListAPIKeys()
			if err != nil {
				t.Fatal(err)
			}
			limiter.set(api.PlatformLimit{Access: c.access})
			refused := func(method, path, body string) {
				t.Helper()
				status, out := send(t, client, method, path, body)
				if code, _ := productError(out); status != http.StatusForbidden || code != c.code {
					t.Fatalf("%s %s %s = %d %s, want 403 %s", method, path, body, status, out, c.code)
				}
			}
			upkeep := func(method, path, body string, want int) []byte {
				t.Helper()
				if !c.served {
					refused(method, path, body)
					return nil
				}
				status, out := send(t, client, method, path, body)
				if status != want {
					t.Fatalf("%s %s %s = %d %s, want %d", method, path, body, status, out, want)
				}
				return out
			}
			deployment := func(id uint) string { return fmt.Sprintf("/api/v1/deployments/%d", id) }

			// Growth stays refused under either limit.
			refused(http.MethodPost, "/api/v1/deployments", `{"model_id":1,"node_uuid":"`+f.node+`"}`)
			refused(http.MethodPost, "/api/v1/nodes", `{"name":"new"}`)
			refused(http.MethodPut, deployment(f.scaled)+"/replicas", `{"replicas":2}`)
			if d, err := st.GetDeployment(f.scaled); err != nil || d.Replicas != 1 {
				t.Fatalf("replicas after a refused scale-up = %+v, %v; want 1", d, err)
			}

			// Waking the sleeping deployment.
			upkeep(http.MethodPost, deployment(f.sleepy)+"/wake", "", http.StatusOK)
			wantSleep := 0
			if !c.served {
				wantSleep = 1
			}
			if got := desiredSleep(t, st, f.sleeper); got != wantSleep {
				t.Fatalf("desired sleep after the wake = %d, want %d", got, wantSleep)
			}

			// A setting.
			upkeep(http.MethodPut, "/api/v1/settings/orphan_cleanup", `true`, http.StatusOK)
			if got, want := st.GetSetting(store.SettingOrphanCleanup) == "true", c.served; got != want {
				t.Fatalf("orphan_cleanup stored = %t, want %t", got, want)
			}
			upkeep(http.MethodPut, "/api/v1/mcp/settings", `{"enabled":true}`, http.StatusOK)
			if got, want := st.GetSetting(store.SettingMCPEnabled) == "true", c.served; got != want {
				t.Fatalf("mcp.enabled stored = %t, want %t", got, want)
			}
			if c.served {
				// Put back, so the next limit starts from the same settings.
				upkeep(http.MethodPut, "/api/v1/settings/orphan_cleanup", `false`, http.StatusOK)
				upkeep(http.MethodPut, "/api/v1/mcp/settings", `{"enabled":false}`, http.StatusOK)
			}

			// An API key: created, scoped, deleted.
			out := upkeep(http.MethodPost, "/api/v1/apikeys", `{"name":"key-`+c.access.String()+`"}`, http.StatusCreated)
			keys, err := st.InTenant(store.DefaultTenantID).ListAPIKeys()
			if err != nil {
				t.Fatal(err)
			}
			if !c.served {
				if len(keys) != len(keysBefore) {
					t.Fatalf("api keys = %d after a refused create, want %d", len(keys), len(keysBefore))
				}
				refused(http.MethodDelete, "/api/v1/apikeys/gwk_none", "")
				return
			}
			var created struct {
				Key string `json:"key"`
			}
			if err := json.Unmarshal(out, &created); err != nil || created.Key == "" {
				t.Fatalf("created key = %s, %v", out, err)
			}
			if len(keys) != len(keysBefore)+1 {
				t.Fatalf("api keys = %d after the create, want %d", len(keys), len(keysBefore)+1)
			}
			prefix := auth.PrefixOf(created.Key)
			upkeep(http.MethodPut, "/api/v1/apikeys/"+prefix+"/scope", `{"all_deployments":true}`, http.StatusOK)
			upkeep(http.MethodDelete, "/api/v1/apikeys/"+prefix, "", http.StatusOK)
			if keys, err := st.InTenant(store.DefaultTenantID).ListAPIKeys(); err != nil || keys[0].Prefix != prefix || keys[0].RevokedAt == nil {
				t.Fatalf("api keys after the delete = %+v, %v; want %s revoked", keys, err, prefix)
			}

			// Without a session an upkeep write is told what an unlimited
			// server tells it.
			anonymous := &testenv.APIClient{Client: &http.Client{}, BaseURL: e.URL()}
			if status, out := send(t, anonymous, http.MethodPut, "/api/v1/settings/orphan_cleanup", `true`); status != http.StatusUnauthorized {
				t.Fatalf("an anonymous setting write = %d %s, want 401", status, out)
			}
		})
	}
	limiter.set(api.PlatformLimit{Access: featuregate.Full})
}
