package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestTenant ./internal/server/api/

// tenantFixture is a store with a deployment serving "chat" and an instance
// in the default tenant and in tenant 2, an account in tenant 2, and the
// handlers over it, with and without the shared list snapshot.
func tenantFixture(t *testing.T) (h *apiHandlers, st *store.Store, mine, theirs *store.Deployment, carol *store.User) {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	// Account 1 is the default tenant's administrator, the owner the
	// fixtures name by default.
	if _, _, _, err := st.EnsureAdmin("admin", "admin-test-password-2026"); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	if carol, _, err = st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9"); err != nil {
		t.Fatal(err)
	}
	if mine, err = createDeployment(st, &store.Deployment{Name: "chat", ServedName: "chat", State: store.DeployActive}); err != nil {
		t.Fatal(err)
	}
	if theirs, err = createDeployment(st, &store.Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "chat", ServedName: "chat", State: store.DeployActive}); err != nil {
		t.Fatal(err)
	}
	for _, inst := range []*store.Instance{{UUID: "mine-1", DeploymentID: mine.ID, State: "running"}, {UUID: "theirs-1", DeploymentID: theirs.ID, State: "running"}} {
		if _, err := st.CreateInstance(inst); err != nil {
			t.Fatal(err)
		}
	}
	return &apiHandlers{d: Deps{Store: st}}, st, mine, theirs, carol
}

// as is r from claims, as the router's authentication leaves it.
func as(r *http.Request, claims auth.Claims) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), identityKey{}, identity{claims: claims}))
}

func listedIDs(t *testing.T, body []byte) []uint {
	t.Helper()
	var page struct {
		Items []struct {
			ID   uint   `json:"id"`
			UUID string `json:"uuid"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	var out []uint
	for _, item := range page.Items {
		out = append(out, item.ID)
	}
	return out
}

// The lists, events and playground answer a caller with its own tenant's
// deployments and instances (ADR 0099 decision 6): a caller of tenant 2
// sees tenant 2's only, the default tenant's administrator the default
// tenant's only, with the list snapshot and without it.
func TestTenantCallersSeeOnlyTheirTenantsDeploymentsAndInstances(t *testing.T) {
	h, st, mine, theirs, carol := tenantFixture(t)
	admin := auth.Claims{UserID: 1, Username: "admin", Role: auth.RoleAdmin, TenantID: uint(store.DefaultTenantID)}
	member := auth.Claims{UserID: carol.ID, Username: "carol", Role: "user", TenantID: 2}
	for _, lists := range []bool{false, true} {
		h.d.Lists = nil
		if lists {
			h.d.Lists = deployment.NewLists(st, nil, nil)
		}
		for _, c := range []struct {
			claims     auth.Claims
			deployment uint
			instance   string
			otherDep   uint
			otherInst  string
		}{
			{admin, mine.ID, "mine-1", theirs.ID, "theirs-1"},
			{member, theirs.ID, "theirs-1", mine.ID, "mine-1"},
		} {
			name := fmt.Sprintf("tenant %d, snapshot %v", c.claims.TenantID, lists)
			rec := httptest.NewRecorder()
			h.listDeployments(rec, as(httptest.NewRequest(http.MethodGet, "/api/v1/deployments?page=1&page_size=20", nil), c.claims))
			if got := listedIDs(t, rec.Body.Bytes()); rec.Code != http.StatusOK || fmt.Sprint(got) != fmt.Sprint([]uint{c.deployment}) {
				t.Fatalf("%s: GET /deployments = %d %v, want only deployment %d", name, rec.Code, got, c.deployment)
			}
			rec = httptest.NewRecorder()
			h.listInstances(rec, as(httptest.NewRequest(http.MethodGet, "/api/v1/instances", nil), c.claims))
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"uuid":"`+c.instance+`"`) || strings.Contains(rec.Body.String(), c.otherInst) {
				t.Fatalf("%s: GET /instances = %d %s, want %s only", name, rec.Code, rec.Body, c.instance)
			}
			rec = httptest.NewRecorder()
			h.instanceEvents(rec, as(withURLParam(httptest.NewRequest(http.MethodGet, "/api/v1/instances/x/events", nil), "uuid", c.otherInst), c.claims))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s: another tenant's instance events = %d %s, want 404", name, rec.Code, rec.Body)
			}
			rec = httptest.NewRecorder()
			h.instanceEvents(rec, as(withURLParam(httptest.NewRequest(http.MethodGet, "/api/v1/instances/x/events", nil), "uuid", c.instance), c.claims))
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":"INSTANCE_CREATED"`) {
				t.Fatalf("%s: its own instance events = %d %s", name, rec.Code, rec.Body)
			}
			rec = httptest.NewRecorder()
			h.deploymentEvents(rec, as(withID(httptest.NewRequest(http.MethodGet, "/api/v1/deployments/x/events", nil), c.otherDep), c.claims))
			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "INSTANCE_CREATED") {
				t.Fatalf("%s: another tenant's deployment events = %d %s, want an empty page", name, rec.Code, rec.Body)
			}
		}
	}

	rec := httptest.NewRecorder()
	h.playgroundModels(rec, as(httptest.NewRequest(http.MethodGet, "/api/v1/playground/models", nil), member))
	var catalog struct {
		Models []struct {
			DeploymentID uint `json:"deployment_id"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &catalog); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("playground models = %d %s (%v)", rec.Code, rec.Body, err)
	}
	for _, m := range catalog.Models {
		if m.DeploymentID != theirs.ID {
			t.Fatalf("tenant 2's playground lists deployment %d of another tenant: %s", m.DeploymentID, rec.Body)
		}
	}
}

// A clone is owned by the caller and made in the caller's tenant; another
// tenant's deployment is not found. A create names the caller as its owner.
func TestTenantCloneIsOwnedByTheCallerAndStaysInItsTenant(t *testing.T) {
	h, st, mine, theirs, carol := tenantFixture(t)
	member := auth.Claims{UserID: carol.ID, Username: "carol", Role: "user", TenantID: 2}
	clone := func(id uint, claims auth.Claims, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.cloneDeployment(rec, as(withID(httptest.NewRequest(http.MethodPost, "/api/v1/deployments/x/clone", strings.NewReader(body)), id), claims))
		return rec
	}
	if rec := clone(mine.ID, member, `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("tenant 2 cloning the default tenant's deployment = %d %s, want 404", rec.Code, rec.Body)
	}
	rec := clone(theirs.ID, member, `{"name":"copy"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("tenant 2 cloning its deployment = %d %s", rec.Code, rec.Body)
	}
	var created struct {
		ID uint `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	stored, err := st.InTenant(2).Deployment(created.ID)
	if err != nil || stored.OwnerAccountID != carol.ID || stored.TenantID != 2 {
		t.Fatalf("tenant 2's clone = %+v (%v), want it in tenant 2 owned by carol (%d)", stored, err, carol.ID)
	}
	// Owned by the default tenant's account 1, the original's owner, a
	// clone by tenant 2's carol is still carol's: the default tenant's
	// administrator clones the default tenant's deployment as account 1.
	dora := auth.Claims{UserID: 9, Username: "dora", Role: "user", TenantID: uint(store.DefaultTenantID)}
	rec = clone(mine.ID, dora, `{"name":"dora-copy"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("dora's clone = %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if stored, err := st.GetDeployment(created.ID); err != nil || stored.OwnerAccountID != 9 || mine.OwnerAccountID != 1 {
		t.Fatalf("dora's clone of account 1's deployment = %+v (%v), want owner 9", stored, err)
	}
	// The served name "chat" is taken in each tenant by its own deployment:
	// a clone named chat is refused, naming that tenant's holder.
	rec = clone(theirs.ID, member, `{"name":"chat"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), fmt.Sprintf(`"deployment_id":%d`, theirs.ID)) {
		t.Fatalf("tenant 2's clone under chat = %d %s, want 409 naming deployment %d", rec.Code, rec.Body, theirs.ID)
	}
}

// Evicting a node is a platform action: it drains every deployment's
// replica on the node, whatever the tenant, and writes each one's event on
// that deployment's timeline in that deployment's tenant (ADR 0099
// decision 2), not in the tenant of the administrator who asked.
func TestEvictingANodeRecordsEachDeploymentsEventInItsTenant(t *testing.T) {
	h, st, _ := schedulingFixture(t)
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	carol, _, err := st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	node, err := st.NodeByUUID("drain-a")
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := createDeployment(st, &store.Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "theirs", Engine: "vllm", NodeID: node.ID, Replicas: 1, Placement: `{"tp":1}`, State: store.DeployActive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "theirs-1", DeploymentID: theirs.ID, NodeID: node.ID, State: proto.InstRunning}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetNodeScheduling("drain-a", store.NodeCordoned); err != nil {
		t.Fatal(err)
	}
	admin := auth.Claims{UserID: 1, Username: "admin", Role: auth.RoleAdmin, TenantID: uint(store.DefaultTenantID)}
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("uuid", "drain-a")
	req := as(httptest.NewRequest(http.MethodPost, "/api/v1/nodes/drain-a/evict", nil), admin)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	h.evictNode(rec, req)
	if rec.Code != http.StatusAccepted || strings.TrimSpace(rec.Body.String()) != `{"evicted":["multi-leader","pinned-1","pool-1","theirs-1"]}` {
		t.Fatalf("evict = %d %s", rec.Code, rec.Body)
	}
	events, err := st.InTenant(2).DeploymentTimeline(theirs.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	restarted := 0
	for _, ev := range events {
		if ev.Code == store.EventReplicaRestarted && strings.Contains(ev.Data, `"actor":"admin"`) && strings.Contains(ev.Data, `"evicted_from":"drain-a"`) {
			restarted++
		}
	}
	if restarted != 1 {
		t.Fatalf("tenant 2's deployment timeline has %d eviction events, want 1: %+v", restarted, events)
	}
	if mine, err := st.InTenant(store.DefaultTenantID).DeploymentTimeline(theirs.ID, 0, 50); err != nil || len(mine) != 0 {
		t.Fatalf("the default tenant reads tenant 2's timeline: %d events (%v)", len(mine), err)
	}
}
