package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/provision"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// DELETE /nodes/{uuid} refused because deployments use the node says which,
// and whether they can all go with it, before any agent is uninstalled; with
// delete_stopped_deployments the stopped, empty ones are deleted together with
// the node (GWKS-558).
func TestDeletingANodeListsTheDeploymentsThatUseIt(t *testing.T) {
	st, node := nodeDeleteFixture(t)
	uninstalls := 0
	h := apiHandlers{d: Deps{Store: st, NodeInstaller: nodeUninstallerStub{uninstall: func(context.Context, provision.SSHProbeRequest) error {
		uninstalls++
		return nil
	}}}}
	pinned, err := createDeployment(st, &store.Deployment{Name: "pinned", ServedName: "pinned", NodeID: node.ID, NodeIDs: fmt.Sprintf("[%d]", node.ID), State: store.DeployStopped})
	if err != nil {
		t.Fatal(err)
	}

	for _, query := range []string{"", "?force=true"} {
		rec := deleteNodeRequest(&h, node.UUID, query)
		want := fmt.Sprintf(`{"code":"NODE_IN_USE","error":"deployments use this node; stop or delete them first, or delete the node together with its stopped deployments","params":{"count":1,"deletable_with_deployments":true,"deployment_count":1,"deployments":[{"id":%d,"instances":0,"name":"pinned","state":"stopped"}]}}`, pinned.ID)
		if rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("refusal %q = %d %s\nwant %s", query, rec.Code, rec.Body, want)
		}
	}
	if uninstalls != 0 {
		t.Fatal("a node deployments use had its agent uninstalled")
	}
	for _, bad := range []string{"?delete_stopped_deployments=maybe", "?delete_stopped_deployments=true&delete_stopped_deployments=false"} {
		if got := deleteNodeRequest(&h, node.UUID, bad); got.Code != http.StatusBadRequest || !strings.Contains(got.Body.String(), `"field":"delete_stopped_deployments"`) {
			t.Fatalf("%s = %d %s", bad, got.Code, got.Body)
		}
	}

	// A deployment still running something on the node keeps it, and nothing
	// goes, even when asked.
	live, err := createDeployment(st, &store.Deployment{Name: "live", ServedName: "live", State: store.DeployActive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "live-1", DeploymentID: live.ID, NodeID: node.ID, State: "running"}); err != nil {
		t.Fatal(err)
	}
	refusal := fmt.Sprintf(`{"code":"NODE_IN_USE","error":"deployments use this node; stop or delete them first, or delete the node together with its stopped deployments","params":{"count":2,"deletable_with_deployments":false,"deployment_count":2,"deployments":[{"id":%d,"instances":0,"name":"pinned","state":"stopped"},{"id":%d,"instances":1,"name":"live","state":"active"}]}}`, pinned.ID, live.ID)
	if got := deleteNodeRequest(&h, node.UUID, "?delete_stopped_deployments=true"); got.Code != http.StatusConflict || strings.TrimSpace(got.Body.String()) != refusal {
		t.Fatalf("with a live deployment = %d %s\nwant %s", got.Code, got.Body, refusal)
	}
	if _, err := st.GetDeployment(pinned.ID); err != nil || uninstalls != 0 {
		t.Fatalf("a refused deletion removed the stopped deployment (%v) or uninstalled the agent (%d)", err, uninstalls)
	}
	assertNodeDeleteImageRows(t, st, node, 1)

	if err := st.DeleteInstance("live-1"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteDeployment(live.ID); err != nil {
		t.Fatal(err)
	}
	rec := deleteNodeRequest(&h, node.UUID, "?delete_stopped_deployments=true")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"deleted","agent_uninstalled":true}` || uninstalls != 1 {
		t.Fatalf("delete with deployments = %d %s (uninstalls %d)", rec.Code, rec.Body, uninstalls)
	}
	if _, err := st.GetDeployment(pinned.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the stopped deployment stayed: %v", err)
	}
	if _, err := st.NodeByUUID(node.UUID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the node stayed: %v", err)
	}
	if got := deleteNodeRequest(&h, node.UUID, ""); got.Code != http.StatusNotFound {
		t.Fatalf("deleting it again = %d", got.Code)
	}
}

// The route carries the parameter through its authentication: an
// unauthenticated request is refused before the handler.
func TestDeletingANodeWithItsDeploymentsRequiresAuthentication(t *testing.T) {
	rig := newTokenRig(t)
	t.Cleanup(func() { _ = rig.st.Close() })
	node, err := rig.st.RegisterNode("auth-node", store.HashToken("auth"), "auth-node")
	if err != nil {
		t.Fatal(err)
	}
	if got := rig.do("", http.MethodDelete, "/api/v1/nodes/"+node.UUID+"?delete_stopped_deployments=true", ""); got.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d", got.Code)
	}
	if _, err := rig.st.NodeByUUID(node.UUID); err != nil {
		t.Fatalf("an unauthenticated request deleted the node: %v", err)
	}
}

// A dead node whose stopped deployment's row on it is stuck in removing (the
// agent will never confirm) is deleted with force and the stopped
// deployment: the row, the node and the deployment all go (GWKS-558 review).
func TestForceDeletingADeadNodeTakesItsStoppedDeploymentAndStuckRow(t *testing.T) {
	st, node := nodeDeleteFixture(t)
	h := apiHandlers{d: Deps{Store: st, NodeInstaller: nodeUninstallerStub{uninstall: func(context.Context, provision.SSHProbeRequest) error {
		t.Fatal("force uninstalled the agent")
		return nil
	}}}}
	dep, err := createDeployment(st, &store.Deployment{Name: "stuck", ServedName: "stuck", NodeID: node.ID, NodeIDs: fmt.Sprintf("[%d]", node.ID), State: store.DeployStopped})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "stuck-1", DeploymentID: dep.ID, NodeID: node.ID, State: "removing"}); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`{"code":"NODE_IN_USE","error":"deployments use this node; stop or delete them first, or delete the node together with its stopped deployments","params":{"count":1,"deletable_with_deployments":true,"deployment_count":1,"deployments":[{"id":%d,"instances":0,"name":"stuck","state":"stopped"}]}}`, dep.ID)
	if rec := deleteNodeRequest(&h, node.UUID, "?force=true"); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("refusal = %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	rec := deleteNodeRequest(&h, node.UUID, "?force=true&delete_stopped_deployments=true")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"deleted","agent_uninstalled":false}` {
		t.Fatalf("force delete with deployments = %d %s", rec.Code, rec.Body)
	}
	if _, err := st.InstanceByUUID("stuck-1"); err == nil {
		t.Fatal("the stuck row outlived its node")
	}
	if _, err := st.GetDeployment(dep.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deployment = %v, want it gone", err)
	}
	if _, err := st.NodeByUUID(node.UUID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("node = %v, want it gone", err)
	}
}

// A deployment that names the node while its agent is being uninstalled
// keeps the node; the refusal says the agent is already gone.
func TestANodeNamedDuringUninstallIsKeptAndSaysTheAgentIsGone(t *testing.T) {
	st, node := nodeDeleteFixture(t)
	var named *store.Deployment
	h := apiHandlers{d: Deps{Store: st, NodeInstaller: nodeUninstallerStub{uninstall: func(context.Context, provision.SSHProbeRequest) error {
		var err error
		named, err = createDeployment(st, &store.Deployment{Name: "late", ServedName: "late", NodeID: node.ID, State: store.DeployActive})
		return err
	}}}}
	rec := deleteNodeRequest(&h, node.UUID, "")
	if named == nil {
		t.Fatal("the uninstall did not run")
	}
	want := fmt.Sprintf(`{"code":"NODE_IN_USE","error":"deployments use this node; stop or delete them first, or delete the node together with its stopped deployments","params":{"agent_uninstalled":true,"count":1,"deletable_with_deployments":false,"deployment_count":1,"deployments":[{"id":%d,"instances":0,"name":"late","state":"active"}]}}`, named.ID)
	if rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("refusal = %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	if _, err := st.NodeByUUID(node.UUID); err != nil {
		t.Fatalf("the node went: %v", err)
	}
}

// An instance placed on the node while its agent is being uninstalled
// keeps the node, with NODE_DELETE_HAS_INSTANCES counting it when no
// deployment row names it; the refusal says the agent is already gone.
//
//	go test -tags tenantguard -count=1 -run '^TestAnInstancePlacedDuringUninstallKeepsTheNode$' ./internal/server/api/
func TestAnInstancePlacedDuringUninstallKeepsTheNode(t *testing.T) {
	st, node := nodeDeleteFixture(t)
	placed := false
	h := apiHandlers{d: Deps{Store: st, NodeInstaller: nodeUninstallerStub{uninstall: func(context.Context, provision.SSHProbeRequest) error {
		// Its deployment row is gone, so only the instance keeps the node.
		err := st.DB().Create(&store.Instance{TenantID: store.DefaultTenantID, DeploymentID: 999999, UUID: "late", NodeID: node.ID, State: proto.InstStarting}).Error
		placed = err == nil
		return err
	}}}}
	rec := deleteNodeRequest(&h, node.UUID, "")
	if !placed {
		t.Fatal("the uninstall did not place the instance")
	}
	const want = `{"code":"NODE_DELETE_HAS_INSTANCES","error":"stop deployments before deleting the node","params":{"agent_uninstalled":true,"instance_count":1}}`
	if rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("refusal = %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	if _, err := st.NodeByUUID(node.UUID); err != nil {
		t.Fatalf("the node went: %v", err)
	}
}

// Every node a PD deployment's units name keeps the node, not only its
// primary one: the node list a PD create, a per-role scale and a failover
// write carries every unit's node (GWKS-586).
func TestAPDDeploymentKeepsEveryNodeItsUnitsName(t *testing.T) {
	h, modelID, st := pdAPIFixture(t)
	created := httptest.NewRecorder()
	h.createDeployment(created, asDeploymentCaller(httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(pdBody(modelID, pdOneEach, "")))))
	if created.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", created.Code, created.Body)
	}
	var out dto.Deployment
	if err := json.Unmarshal(created.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	// A per-role scale writes the node list again: both nodes are still
	// named after it.
	if rec := pdOpsRequest(h.updatePD, http.MethodPut, out.ID, `{"roles":{"prefill":{"units":[{"node_uuid":"pd-a","gpus":[1]}]}}}`); rec.Code != http.StatusOK {
		t.Fatalf("scale = %d %s", rec.Code, rec.Body)
	}
	if err := st.SetDeploymentState(out.ID, store.DeployStopped); err != nil {
		t.Fatal(err)
	}
	for _, node := range []string{"pd-a", "pd-b"} {
		rec := deleteNodeRequest(h, node, "?force=true")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"NODE_IN_USE"`) || !strings.Contains(rec.Body.String(), fmt.Sprintf(`"id":%d`, out.ID)) {
			t.Fatalf("deleting %s = %d %s", node, rec.Code, rec.Body)
		}
	}
}
