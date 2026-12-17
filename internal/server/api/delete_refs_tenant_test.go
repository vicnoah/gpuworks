package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/provision"
	"gpuworks.ai/gpuworks/internal/server/slurmcluster"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestDeletingA.*ReferencedByTwoTenants' ./internal/server/api/

// The callers of the tests below, as the router's authentication leaves
// them. Every one but the platform administrator reaches a deletion handler
// only here: the role ceiling refuses them models.delete (and tenant 2's
// nodes.delete) before the handler, which still applies the rule itself.
var (
	platformAdministrator = auth.Claims{UserID: 1, Username: "admin", Role: auth.RoleAdmin, TenantID: uint(store.DefaultTenantID)}
	defaultTenantMember   = auth.Claims{UserID: 1, Username: "member", Role: "user", TenantID: uint(store.DefaultTenantID)}
	secondTenantAdmin     = auth.Claims{Username: "carol", Role: auth.RoleAdmin, TenantID: 2}
)

// referencedByTwoTenants makes a stopped deployment "mine" in the default
// tenant and "their-secret" in tenant 2, both made by place, which points
// them at the model or node being deleted. Account 1 must be the default
// tenant's (the fixtures' default owner), so it is made first.
func referencedByTwoTenants(t *testing.T, st *store.Store, place func(*store.Deployment)) (mine, theirs *store.Deployment) {
	t.Helper()
	if _, _, _, err := st.EnsureAdmin("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	carol, _, err := st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	mine = &store.Deployment{Name: "mine", ServedName: "mine", State: store.DeployStopped}
	theirs = &store.Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "their-secret", ServedName: "their-secret", State: store.DeployStopped}
	for _, dep := range []*store.Deployment{mine, theirs} {
		place(dep)
		if _, err := createDeployment(st, dep); err != nil {
			t.Fatal(err)
		}
	}
	return mine, theirs
}

func assertDeploymentsStay(t *testing.T, st *store.Store, deps ...*store.Deployment) {
	t.Helper()
	for _, dep := range deps {
		if _, err := st.GetDeployment(dep.ID); err != nil {
			t.Fatalf("a refused deletion removed deployment %s: %v", dep.Name, err)
		}
	}
}

func assertDeploymentsDeleted(t *testing.T, st *store.Store, deps ...*store.Deployment) {
	t.Helper()
	for _, dep := range deps {
		if _, err := st.GetDeployment(dep.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("deployment %s = %v, want it deleted", dep.Name, err)
		}
	}
}

// A model is platform data every tenant's deployments may name. Its
// refusal names only the caller's tenant's deployments and counts the
// others in other_tenants; their idle deployments go with it only for a
// platform administrator, and any other caller's deletion with them is
// refused whole (ADR 0099 decision 7). DELETE /models/{id} and each item of
// POST /models/batch-delete answer alike.
func TestDeletingAModelReferencedByTwoTenants(t *testing.T) {
	rig := newTokenRig(t)
	t.Cleanup(func() { _ = rig.st.Close() })
	model, err := rig.st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/shared", Revision: "main", Name: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	mine, theirs := referencedByTwoTenants(t, rig.st, func(d *store.Deployment) { d.ModelID = model.ID })
	path := fmt.Sprintf("/api/v1/models/%d", model.ID)
	h := &apiHandlers{d: Deps{Store: rig.st}}
	asCaller := func(claims auth.Claims, method, target, body string) *httptest.ResponseRecorder {
		req := as(httptest.NewRequest(method, target, strings.NewReader(body)), claims)
		req = withNodeRecoveryURLParam(req, "id", fmt.Sprint(model.ID))
		rec := httptest.NewRecorder()
		if method == http.MethodDelete {
			h.deleteModel(rec, req)
		} else {
			h.batchDeleteModels(rec, req)
		}
		return rec
	}
	const refusal = `{"code":"MODEL_IN_USE","error":"The model is referenced by a deployment. Delete the related deployments first.","params":`

	// The platform administrator, through the router: only its tenant's
	// deployment is named, and both may go with the model.
	want := refusal + fmt.Sprintf(`{"count":1,"deletable_with_deployments":true,"deployment_count":2,"deployments":[{"id":%d,"instances":0,"name":"mine","state":"stopped"}],"other_tenants":1}}`, mine.ID)
	if rec := rig.do(rig.session, http.MethodDelete, path, ""); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("platform administrator's refusal = %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	// A member of the default tenant may not delete tenant 2's deployment:
	// the option is not offered, and asking for it deletes nothing.
	want = refusal + fmt.Sprintf(`{"count":1,"deletable_with_deployments":false,"deployment_count":2,"deployments":[{"id":%d,"instances":0,"name":"mine","state":"stopped"}],"other_tenants":1}}`, mine.ID)
	for _, query := range []string{"", "?delete_stopped_deployments=true"} {
		if rec := asCaller(defaultTenantMember, http.MethodDelete, path+query, ""); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("member's refusal %q = %d %s\nwant %s", query, rec.Code, rec.Body, want)
		}
	}
	// Tenant 2's administrator sees its own deployment and counts ours.
	want = refusal + fmt.Sprintf(`{"count":1,"deletable_with_deployments":false,"deployment_count":2,"deployments":[{"id":%d,"instances":0,"name":"their-secret","state":"stopped"}],"other_tenants":1}}`, theirs.ID)
	if rec := asCaller(secondTenantAdmin, http.MethodDelete, path+"?delete_stopped_deployments=true", ""); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("tenant 2's refusal = %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	batch := fmt.Sprintf(`{"ids":[%d],"delete_stopped_deployments":true}`, model.ID)
	want = fmt.Sprintf(`{"total":1,"deleted":0,"not_found":0,"failed":1,"items":[{"id":%d,"name":"shared","status":"failed","code":"MODEL_IN_USE","params":{"count":1,"deletable_with_deployments":false,"deployment_count":2,"deployments":[{"id":%d,"instances":0,"name":"mine","state":"stopped"}],"other_tenants":1},"message":"The model is referenced by a deployment. Delete the related deployments first."}]}`, model.ID, mine.ID)
	if rec := asCaller(defaultTenantMember, http.MethodPost, "/api/v1/models/batch-delete", batch); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("member's batch deletion = %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	if _, err := rig.st.GetModel(model.ID); err != nil {
		t.Fatalf("a refused deletion removed the model: %v", err)
	}
	assertDeploymentsStay(t, rig.st, mine, theirs)

	// The platform administrator's batch deletion takes both deployments;
	// its answer names its tenant's and counts the other.
	want = fmt.Sprintf(`{"total":1,"deleted":1,"not_found":0,"failed":0,"items":[{"id":%d,"name":"shared","status":"deleted","deleted_deployments":[{"id":%d,"name":"mine"}],"deleted_other_tenants":1}]}`, model.ID, mine.ID)
	if rec := rig.do(rig.session, http.MethodPost, "/api/v1/models/batch-delete", batch); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("platform administrator's batch deletion = %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	if _, err := rig.st.GetModel(model.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("model = %v, want it deleted", err)
	}
	assertDeploymentsDeleted(t, rig.st, mine, theirs)
}

// A single model's deletion by the platform administrator takes another
// tenant's idle deployment too.
func TestDeletingAModelReferencedByTwoTenantsAsThePlatformAdministrator(t *testing.T) {
	rig := newTokenRig(t)
	t.Cleanup(func() { _ = rig.st.Close() })
	model, err := rig.st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/shared", Revision: "main", Name: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	mine, theirs := referencedByTwoTenants(t, rig.st, func(d *store.Deployment) { d.ModelID = model.ID })
	if rec := rig.do(rig.session, http.MethodDelete, fmt.Sprintf("/api/v1/models/%d?delete_stopped_deployments=true", model.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("platform administrator's deletion = %d %s", rec.Code, rec.Body)
	}
	assertDeploymentsDeleted(t, rig.st, mine, theirs)
}

// A node is platform data too: DELETE /nodes/{uuid} names only the caller's
// tenant's deployments, counts the others, and takes another tenant's idle
// deployment with the node only for a platform administrator, before any
// agent is uninstalled (ADR 0099 decision 7).
func TestDeletingANodeReferencedByTwoTenants(t *testing.T) {
	st, node := nodeDeleteFixture(t)
	uninstalls := 0
	h := &apiHandlers{d: Deps{Store: st, NodeInstaller: nodeUninstallerStub{uninstall: func(context.Context, provision.SSHProbeRequest) error {
		uninstalls++
		return nil
	}}}}
	mine, theirs := referencedByTwoTenants(t, st, func(d *store.Deployment) {
		d.NodeID, d.NodeIDs = node.ID, fmt.Sprintf("[%d]", node.ID)
	})
	asCaller := func(claims auth.Claims, query string) *httptest.ResponseRecorder {
		req := as(httptest.NewRequest(http.MethodDelete, "/api/v1/nodes/"+node.UUID+query, nil), claims)
		req = withNodeRecoveryURLParam(req, "uuid", node.UUID)
		rec := httptest.NewRecorder()
		h.deleteNode(rec, req)
		return rec
	}
	const refusal = `{"code":"NODE_IN_USE","error":"deployments use this node; stop or delete them first, or delete the node together with its stopped deployments","params":`

	want := refusal + fmt.Sprintf(`{"count":1,"deletable_with_deployments":false,"deployment_count":2,"deployments":[{"id":%d,"instances":0,"name":"mine","state":"stopped"}],"other_tenants":1}}`, mine.ID)
	for _, query := range []string{"", "?delete_stopped_deployments=true", "?force=true&delete_stopped_deployments=true"} {
		if rec := asCaller(defaultTenantMember, query); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("member's refusal %q = %d %s\nwant %s", query, rec.Code, rec.Body, want)
		}
	}
	want = refusal + fmt.Sprintf(`{"count":1,"deletable_with_deployments":false,"deployment_count":2,"deployments":[{"id":%d,"instances":0,"name":"their-secret","state":"stopped"}],"other_tenants":1}}`, theirs.ID)
	if rec := asCaller(secondTenantAdmin, "?delete_stopped_deployments=true"); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("tenant 2's refusal = %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	want = refusal + fmt.Sprintf(`{"count":1,"deletable_with_deployments":true,"deployment_count":2,"deployments":[{"id":%d,"instances":0,"name":"mine","state":"stopped"}],"other_tenants":1}}`, mine.ID)
	if rec := asCaller(platformAdministrator, ""); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("platform administrator's refusal = %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	if uninstalls != 0 {
		t.Fatalf("a refused deletion uninstalled the agent %d times", uninstalls)
	}
	if _, err := st.NodeByUUID(node.UUID); err != nil {
		t.Fatalf("a refused deletion removed the node: %v", err)
	}
	assertDeploymentsStay(t, st, mine, theirs)

	if rec := asCaller(platformAdministrator, "?delete_stopped_deployments=true"); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"deleted","agent_uninstalled":true}` || uninstalls != 1 {
		t.Fatalf("platform administrator's deletion = %d %s (uninstalls %d)", rec.Code, rec.Body, uninstalls)
	}
	if _, err := st.NodeByUUID(node.UUID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("node = %v, want it deleted", err)
	}
	assertDeploymentsDeleted(t, st, mine, theirs)
}

// A deployment that names a Slurm entry's node between the handler's check
// and the node's deletion keeps the node, and the refusal answers for the
// caller: a member of the default tenant is not offered taking tenant 2's
// deployment, as the platform's own deletion would be (ADR 0099 decision 7).
//
//	go test -tags tenantguard -count=1 -run '^TestASlurmEntryDeletionRacedByDeploymentsAnswersForItsCaller$' ./internal/server/api/
func TestASlurmEntryDeletionRacedByDeploymentsAnswersForItsCaller(t *testing.T) {
	rig := newTokenRig(t)
	uuid, _ := enrolledSlurmNode(t, rig, "gpu-1")
	var node store.Node
	if err := rig.st.DB().Where("slurm_node = ?", "gpu-1").First(&node).Error; err != nil {
		t.Fatal(err)
	}
	mine, theirs := referencedByTwoTenants(t, rig.st, func(*store.Deployment) {})
	// Revoking the entry, between the check and the deletion, is when both
	// deployments come to name the node.
	if err := rig.st.DB().Exec(fmt.Sprintf(`CREATE TRIGGER deployments_name_the_node_meanwhile AFTER UPDATE OF revoked_at ON slurm_clusters
		BEGIN UPDATE deployments SET node_id = %d, node_ids = '[%d]' WHERE id IN (%d, %d); END`, node.ID, node.ID, mine.ID, theirs.ID)).Error; err != nil {
		t.Fatal(err)
	}
	h := &apiHandlers{slurm: slurmcluster.New(), d: Deps{Store: rig.st}}
	req := as(httptest.NewRequest(http.MethodDelete, "/api/v1/slurm/clusters/"+uuid+"?with_offline_nodes=true", nil), defaultTenantMember)
	req = withNodeRecoveryURLParam(req, "uuid", uuid)
	rec := httptest.NewRecorder()
	h.deleteSlurmCluster(rec, req)
	want := `{"code":"NODE_IN_USE","error":"deployments use this node; stop or delete them first, or delete the node together with its stopped deployments","params":` +
		fmt.Sprintf(`{"count":1,"deletable_with_deployments":false,"deployment_count":2,"deployments":[{"id":%d,"instances":0,"name":"mine","state":"stopped"}],"other_tenants":1}}`, mine.ID)
	if rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("raced deletion = %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	if _, err := rig.st.NodeByUUID(node.UUID); err != nil {
		t.Fatalf("the raced deletion removed the node: %v", err)
	}
	assertDeploymentsStay(t, rig.st, mine, theirs)
	if c, err := rig.st.SlurmClusterByUUID(uuid); err != nil || c.RevokedAt == nil {
		t.Fatalf("after the raced refusal the entry = %+v, %v; want it kept and revoked", c, err)
	}
}
