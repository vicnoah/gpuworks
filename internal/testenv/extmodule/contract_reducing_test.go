package extmodule

import (
	"fmt"
	"net/http"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// reducingFixture is what one limited server's reducing writes act on: a
// node with two cards that carries a deployment of three replicas and a
// deployment of two nodes per replica, a second deployment to delete, and
// a node with nothing on it to delete.
type reducingFixture struct {
	node, spare           string
	scaled, multi, doomed uint
}

func newReducingFixture(t *testing.T, e *testenv.Env, name string) reducingFixture {
	t.Helper()
	st := e.Store()
	node, _, err := st.CreateNodePending(name)
	if err != nil {
		t.Fatal(err)
	}
	reportCards(t, e, node.UUID, 2)
	spare, _, err := st.CreateNodePending(name + "-spare")
	if err != nil {
		t.Fatal(err)
	}
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/" + name, Revision: "main", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	deployment := func(served string, replicas, nodes int) uint {
		d, err := createDeployment(st, &store.Deployment{ModelID: model.ID, NodeID: node.ID, ServedName: name + "-" + served, Engine: "vllm",
			State: store.DeployActive, Replicas: replicas, NNodes: nodes})
		if err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	return reducingFixture{node: node.UUID, spare: spare.UUID, scaled: deployment("scaled", 3, 1), multi: deployment("multi", 2, 2), doomed: deployment("doomed", 1, 1)}
}

// On a server limited to read-only or locked, an operator can still bring
// its usage down and take hardware out: stop and delete a deployment, scale
// one to fewer replicas, delete a node, and take a node or a card out of
// service (ADR 0091). The writes that add or grow on the same resources
// stay refused with the limit's code: starting and creating a deployment,
// scaling to as many or more replicas, adding a node, making a node or a
// card schedulable again. A write whose effect depends on its body is
// decided from the body and refused when the body does not say it reduces.
// A caller who has not signed in gets the 401 an unlimited server gives.
//
// An extension that limits the server relies on this list; it is the closed
// category platform_limit_reducing.go names.
func TestReducingWritesAreServedUnderAnyPlatformLimit(t *testing.T) {
	limiter := newFakeLimiter(featuregate.Full)
	e := testenv.NewWithExtensions(t, app.Extensions{Modules: []app.Module{&fakeModule{name: "fake", limiter: limiter}}}, nil)
	client := e.API(t)
	for _, c := range []struct {
		access featuregate.Access
		code   string
	}{{featuregate.ReadOnly, messages.ErrorPlatformReadOnly}, {featuregate.Locked, messages.ErrorPlatformLocked}} {
		t.Run(c.access.String(), func(t *testing.T) {
			limiter.set(api.PlatformLimit{Access: featuregate.Full})
			f := newReducingFixture(t, e, "reducing-"+c.access.String())
			limiter.set(api.PlatformLimit{Access: c.access})
			st := e.Store()
			served := func(method, path, body string, want int) {
				t.Helper()
				if status, out := send(t, client, method, path, body); status != want {
					t.Fatalf("%s %s %s = %d %s, want %d", method, path, body, status, out, want)
				}
			}
			refused := func(method, path, body string) {
				t.Helper()
				status, out := send(t, client, method, path, body)
				if code, _ := productError(out); status != http.StatusForbidden || code != c.code {
					t.Fatalf("%s %s %s = %d %s, want 403 %s", method, path, body, status, out, c.code)
				}
			}
			replicasOf := func(id uint) int {
				t.Helper()
				d, err := st.GetDeployment(id)
				if err != nil {
					t.Fatal(err)
				}
				return d.Replicas
			}
			deployment := func(id uint) string { return fmt.Sprintf("/api/v1/deployments/%d", id) }

			// Fewer replicas is served; as many or more is a growth, and a
			// body that is not a count, or cannot be read, does not say it
			// reduces.
			replicas := deployment(f.scaled) + "/replicas"
			refused(http.MethodPut, replicas, `{"replicas":4}`)
			refused(http.MethodPut, replicas, `{"replicas":3}`)
			refused(http.MethodPut, replicas, `{"replicas":2,"place_on":["`+f.node+`"]}`)
			refused(http.MethodPut, replicas, `{"units":[{"node_uuid":"`+f.node+`"}]}`)
			refused(http.MethodPut, replicas, `{"replicas":2,"unknown":true}`)
			refused(http.MethodPut, replicas, `{"replicas":`)
			refused(http.MethodPut, replicas, ``)
			if got := replicasOf(f.scaled); got != 3 {
				t.Fatalf("replicas after the refused writes = %d, want 3", got)
			}
			served(http.MethodPut, replicas, `{"replicas":2}`, http.StatusOK)
			if got := replicasOf(f.scaled); got != 2 {
				t.Fatalf("replicas after scaling down = %d, want 2", got)
			}
			refused(http.MethodPut, replicas, `{"replicas":3}`)
			// A deployment of several nodes per replica writes its replicas
			// without comparing the count, so under a limit none of its
			// scaling is decided to reduce.
			refused(http.MethodPut, deployment(f.multi)+"/replicas", `{"replicas":1}`)
			if got := replicasOf(f.multi); got != 2 {
				t.Fatalf("multi-node replicas = %d, want 2", got)
			}

			// Stopping is served; starting again is a growth.
			served(http.MethodPost, deployment(f.scaled)+"/stop", "", http.StatusOK)
			if d, err := st.GetDeployment(f.scaled); err != nil || d.State != store.DeployStopped {
				t.Fatalf("deployment after stop = %+v, %v", d, err)
			}
			refused(http.MethodPost, deployment(f.scaled)+"/start", "")
			if d, err := st.GetDeployment(f.scaled); err != nil || d.State != store.DeployStopped {
				t.Fatalf("deployment after a refused start = %+v, %v", d, err)
			}

			// Deleting a deployment is served; creating one is a growth.
			served(http.MethodDelete, deployment(f.doomed), "", http.StatusAccepted)
			if d, err := st.GetDeployment(f.doomed); err != nil || d.State != store.DeployDeleting {
				t.Fatalf("deployment after delete = %+v, %v", d, err)
			}
			refused(http.MethodPost, "/api/v1/deployments", `{"model_id":1,"node_uuid":"`+f.node+`"}`)

			// A node out of service, cordoned or draining, is served; making
			// it schedulable again is a growth.
			scheduling := "/api/v1/nodes/" + f.node + "/scheduling"
			served(http.MethodPut, scheduling, `{"scheduling":"cordoned"}`, http.StatusOK)
			served(http.MethodPut, scheduling, `{"scheduling":"draining"}`, http.StatusOK)
			refused(http.MethodPut, scheduling, `{"scheduling":"schedulable"}`)
			refused(http.MethodPut, scheduling, `{"scheduling":"paused"}`)
			refused(http.MethodPut, scheduling, `{"scheduling":"cordoned","reason":"x"}`)
			if s, _ := schedulingOf(t, e, f.node); s != store.NodeDraining {
				t.Fatalf("node scheduling = %q, want draining", s)
			}

			// A card out of service is served; schedulable again is a growth.
			cards := "/api/v1/nodes/" + f.node + "/gpus/scheduling"
			served(http.MethodPut, cards, `{"pcie_bdf":"0000:3f:00.0","scheduling":"stopped"}`, http.StatusOK)
			refused(http.MethodPut, cards, `{"pcie_bdf":"0000:3f:00.0","scheduling":"schedulable"}`)
			refused(http.MethodPut, cards, `{"pcie_bdf":"0000:3f:00.0"}`)
			if card := cardRow(t, e, f.node, "pci:0000:3f:00.0"); !card.SchedulingStopped || card.CanTakeWork() {
				t.Fatalf("card after stopping = %+v, want its scheduling stopped", card)
			}

			// Deleting a node is served; adding one is a growth.
			served(http.MethodDelete, "/api/v1/nodes/"+f.spare+"?force=true", "", http.StatusOK)
			if _, err := st.NodeByUUID(f.spare); err == nil {
				t.Fatal("the deleted node is still there")
			}
			refused(http.MethodPost, "/api/v1/nodes", `{"name":"new"}`)

			// Without a session a reducing write is told what an unlimited
			// server tells it, whether or not its body reduces.
			anonymous := &testenv.APIClient{Client: &http.Client{}, BaseURL: e.URL()}
			for _, w := range []struct{ method, path, body string }{
				{http.MethodPost, deployment(f.multi) + "/stop", ""},
				{http.MethodPut, deployment(f.multi) + "/replicas", `{"replicas":1}`},
				{http.MethodPut, scheduling, `{"scheduling":"cordoned"}`},
				{http.MethodPut, scheduling, `{"scheduling":"schedulable"}`},
				{http.MethodPut, cards, `{"pcie_bdf":"0000:4f:00.0","scheduling":"stopped"}`},
			} {
				if status, out := send(t, anonymous, w.method, w.path, w.body); status != http.StatusUnauthorized {
					t.Fatalf("an anonymous %s %s %s = %d %s, want 401", w.method, w.path, w.body, status, out)
				}
			}
			if d, err := st.GetDeployment(f.multi); err != nil || d.State != store.DeployActive || d.Replicas != 2 {
				t.Fatalf("multi-node deployment after anonymous writes = %+v, %v", d, err)
			}
		})
	}
	limiter.set(api.PlatformLimit{Access: featuregate.Full})
}
