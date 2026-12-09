package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/server/uxrecord"
)

// Run with the tag the tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestGatewayRoutes' ./internal/server/proxy/

// tenantRoutingRig is newKeyScopeRig (alpha and beta in the default
// tenant) with tenant 2 serving its own alpha and a gamma, each one
// deployment with a running instance, and a key in each tenant.
type tenantRoutingRig struct {
	*keyScopeRig
	theirAlpha, gamma uint
	carol             uint
	mineKey, theirKey string
}

func newTenantRoutingRig(t *testing.T) *tenantRoutingRig {
	t.Helper()
	rig := &tenantRoutingRig{keyScopeRig: newKeyScopeRig(t)}
	st := rig.st
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	second := st.InTenant(2)
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	rig.carol = carol.ID
	alpha, err := st.GetDeployment(rig.alpha)
	if err != nil {
		t.Fatal(err)
	}
	// The playground serves only the operations a deployment's model
	// declares; the shared model declares chat, as a chat model does.
	if err := st.DB().Model(&store.Model{}).Where("id = ?", alpha.ModelID).Update("operations", `[{"type":"openai.chat","endpoint":"/v1/chat/completions"}]`).Error; err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"alpha", "gamma"} {
		dep, err := createDeployment(st, &store.Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: name, ModelID: alpha.ModelID, NodeID: alpha.NodeID, ServedName: name, Engine: "vllm", State: "active"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateInstance(&store.Instance{UUID: "their-" + name, DeploymentID: dep.ID, NodeID: alpha.NodeID, State: proto.InstRunning, APIPort: 31000 + i, Ports: "[31000]"}); err != nil {
			t.Fatal(err)
		}
		if name == "alpha" {
			rig.theirAlpha = dep.ID
		} else {
			rig.gamma = dep.ID
		}
	}
	if rig.mineKey, err = st.InTenant(store.DefaultTenantID).CreateAPIKey("mine", 0); err != nil {
		t.Fatal(err)
	}
	if rig.theirKey, err = second.CreateAPIKey("theirs", carol.ID); err != nil {
		t.Fatal(err)
	}
	rig.p.routes.rebuild()
	return rig
}

// A key reaches only its tenant's deployments (ADR 0099 decision 4): the
// same served name in two tenants routes each key to its own tenant's
// deployment, a served name only another tenant has does not exist for the
// key (MODEL_NOT_FOUND, never MODEL_ACCESS_DENIED), /v1/models and /v1/key
// list only the key's tenant, and all of it holds on the store fallback
// too, when the route table has not been built.
func TestGatewayRoutesAKeyOnlyToItsTenant(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		name := "route table"
		if fallback {
			name = "store fallback"
		}
		t.Run(name, func(t *testing.T) {
			rig := newTenantRoutingRig(t)
			if fallback {
				rig.p.routes.current.Store(&routeSnapshot{byName: map[routeKey][]*routeDeployment{}, byID: map[uint]*routeDeployment{}, nodeUUID: map[uint]string{}})
			}
			for _, c := range []struct {
				key, model string
				dep        uint
			}{
				{rig.mineKey, "alpha", rig.alpha},
				{rig.mineKey, "beta", rig.beta},
				{rig.theirKey, "alpha", rig.theirAlpha},
				{rig.theirKey, "gamma", rig.gamma},
			} {
				identity, err := rig.st.ResolveAPIKey(c.key)
				if err != nil {
					t.Fatal(err)
				}
				ctx := uxrecord.WithCaller(context.Background(), uxrecord.Caller{TenantID: identity.TenantID})
				dep, _, rejection, _ := rig.p.selectForRequest(ctx, c.model, "")
				if rejection != nil || dep == nil || dep.ID != c.dep {
					t.Fatalf("key of tenant %d asking for %s chose %+v (%v), want deployment %d", identity.TenantID, c.model, dep, rejection, c.dep)
				}
			}
			for _, c := range []struct{ key, model string }{{rig.mineKey, "gamma"}, {rig.theirKey, "beta"}} {
				code, body := rig.chat(t, c.key, c.model)
				if code != http.StatusNotFound || !strings.Contains(body, ErrorModelNotFound) {
					t.Fatalf("a key asking for another tenant's %s = %d %s, want %s", c.model, code, body, ErrorModelNotFound)
				}
			}
		})
	}
	rig := newTenantRoutingRig(t)
	if got := strings.Join(rig.models(t, rig.mineKey), ","); got != "alpha,beta" {
		t.Fatalf("/v1/models of the default tenant's key = %s, want alpha,beta", got)
	}
	if got := strings.Join(rig.models(t, rig.theirKey), ","); got != "alpha,gamma" {
		t.Fatalf("/v1/models of tenant 2's key = %s, want alpha,gamma", got)
	}
	req := httptest.NewRequest(http.MethodGet, KeyPath, nil)
	req.Header.Set("Authorization", "Bearer "+rig.theirKey)
	rec := httptest.NewRecorder()
	rig.p.KeyHandler()(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"gamma"`) || strings.Contains(rec.Body.String(), `"beta"`) {
		t.Fatalf("/v1/key of tenant 2's key = %d %s, want gamma and not beta", rec.Code, rec.Body)
	}
}

// MODEL_ACCESS_DENIED is left for a deployment of the key's own tenant
// outside its scope: a restricted key of tenant 2 asking for its tenant's
// gamma is denied, while asking for the default tenant's beta is not found.
func TestGatewayDeniesOnlyWithinTheKeysTenant(t *testing.T) {
	rig := newTenantRoutingRig(t)
	scoped, err := rig.st.InTenant(2).CreateScopedAPIKey("their-scoped", rig.carol, store.APIKeyScope{Restricted: true, DeploymentIDs: []uint{rig.theirAlpha}})
	if err != nil {
		t.Fatal(err)
	}
	if code, body := rig.chat(t, scoped, "gamma"); code != http.StatusForbidden || !strings.Contains(body, ErrorModelAccessDenied) {
		t.Fatalf("a scoped key asking for its tenant's gamma = %d %s, want %s", code, body, ErrorModelAccessDenied)
	}
	if code, body := rig.chat(t, scoped, "beta"); code != http.StatusNotFound || !strings.Contains(body, ErrorModelNotFound) {
		t.Fatalf("a scoped key asking for another tenant's beta = %d %s, want %s", code, body, ErrorModelNotFound)
	}
	if code, body := rig.chat(t, scoped, "alpha"); code != http.StatusOK {
		t.Fatalf("a scoped key asking for its alpha = %d %s", code, body)
	}
}

// The playground routes in the signed-in account's tenant, and a pinned
// instance of another tenant does not exist for it.
func TestGatewayPlaygroundRoutesInTheAccountsTenant(t *testing.T) {
	rig := newTenantRoutingRig(t)
	ask := func(model, pin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/playground/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","messages":[]}`))
		req.Header.Set("Content-Type", "application/json")
		if pin != "" {
			req.Header.Set(instanceHeader, pin)
		}
		req = req.WithContext(auth.WithClaims(req.Context(), auth.Claims{UserID: rig.carol, TenantID: 2, Role: auth.RoleAdmin}))
		rec := httptest.NewRecorder()
		rig.p.PlaygroundHandler(nil)(rec, req)
		return rec
	}
	if rec := ask("gamma", ""); rec.Code != http.StatusOK {
		t.Fatalf("tenant 2's playground asking for its gamma = %d %s", rec.Code, rec.Body)
	}
	if rec := ask("beta", ""); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), ErrorModelNotFound) {
		t.Fatalf("tenant 2's playground asking for the default tenant's beta = %d %s", rec.Code, rec.Body)
	}
	if rec := ask("alpha", "alpha-instance"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), ErrorInstanceNotFound) {
		t.Fatalf("tenant 2's playground pinning the default tenant's instance = %d %s", rec.Code, rec.Body)
	}
}

// The platform's probe of one replica (POST /deployments/{id}/catalog-template
// tests the operations a deployment serves through it) finds the replica
// of a deployment of any tenant: it acts in the deployment's tenant, not in
// the default tenant a request without a caller is in (ADR 0099 decision 4).
func TestInstanceProbeFindsTheReplicaInItsDeploymentsTenant(t *testing.T) {
	rig := newTenantRoutingRig(t)
	for _, c := range []struct {
		dep  uint
		uuid string
	}{{rig.alpha, "alpha-instance"}, {rig.theirAlpha, "their-alpha"}} {
		dep, err := rig.st.GetDeployment(c.dep)
		if err != nil {
			t.Fatal(err)
		}
		req, err := probeRequest(context.Background(), uint(dep.TenantID), chatPath, c.uuid)
		if err != nil {
			t.Fatal(err)
		}
		selected, _, pinned, rejection, _ := rig.p.pinnedTarget(req, dep.ServedName)
		if !pinned || rejection != nil || selected == nil || selected.ID != c.dep {
			t.Fatalf("probe of %s in tenant %d: pinned %v, rejection %v, selected %+v", c.uuid, dep.TenantID, pinned, rejection, selected)
		}
	}
}
