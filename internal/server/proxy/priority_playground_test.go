package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A playground request (a server-origin evaluation's too) runs at the class
// the signed-in user names, any class, and at the default without one.
func TestPlaygroundRequestsRunAtTheClassNamed(t *testing.T) {
	rig := newPriorityRig(t)
	// The playground serves only the operations a deployment declares.
	dep, err := rig.st.GetDeployment(rig.deployments["s"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.SetModelInferenceConfig(dep.ModelID, `[{"type":"openai.chat"}]`, `["text"]`); err != nil {
		t.Fatal(err)
	}
	carol := rig.secondTenantServesS(t, dep)
	for _, tc := range []struct {
		name, asked, class string
		role               string
		tenant, user       uint
		status             int
		engine             any
	}{
		{name: "nothing named: the default", class: "normal", status: http.StatusOK, engine: nil},
		{name: "above normal", asked: "Critical", class: "critical", status: http.StatusOK, engine: float64(40)},
		{name: "below normal", asked: "batch", class: "batch", status: http.StatusOK, engine: float64(-40)},
		{name: "no such class", asked: "platinum", status: http.StatusBadRequest},
		// Only an administrator may name any class; anyone else runs at the default.
		{name: "not an administrator", asked: "critical", role: "user", class: "normal", status: http.StatusOK, engine: nil},
		// Assigning a class is a platform action: another tenant's
		// administrator runs at the default too (ADR 0101 decision 3).
		{name: "another tenant's administrator", asked: "critical", tenant: 2, user: carol.ID, class: "normal", status: http.StatusOK, engine: nil},
	} {
		if tc.role == "" {
			tc.role = "admin"
		}
		if tc.user == 0 {
			tc.user = 1
		}
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/playground/v1/chat/completions", strings.NewReader(`{"model":"s","messages":[]}`))
			req = req.WithContext(auth.WithClaims(req.Context(), auth.Claims{UserID: tc.user, Username: "admin", Role: tc.role, TenantID: tc.tenant}))
			req.Header.Set("Content-Type", "application/json")
			if tc.asked != "" {
				req.Header.Set(priorityClassHeader, tc.asked)
			}
			rec := httptest.NewRecorder()
			rig.p.PlaygroundHandler(nil)(rec, req)
			rig.mu.Lock()
			defer rig.mu.Unlock()
			if rec.Code != tc.status {
				t.Fatalf("status = %d %s", rec.Code, rec.Body)
			}
			if tc.status != http.StatusOK {
				if len(rig.seen) != 0 {
					t.Fatal("a refused class reached the engine")
				}
				return
			}
			if got := rec.Header().Get(priorityClassHeader); got != tc.class {
				t.Fatalf("answered class = %q", got)
			}
			if len(rig.seen) != 1 || rig.seen[0]["priority"] != tc.engine {
				t.Fatalf("engine priority = %v", rig.seen)
			}
			rig.seen, rig.hdr, rig.raw = nil, nil, nil
		})
	}
	// An unknown class is refused before a deployment is chosen: a model
	// nobody serves answers the class's 400, not its own 404, so a sleeping
	// one is not woken for it either.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/playground/v1/chat/completions", strings.NewReader(`{"model":"nobody","messages":[]}`))
	req = req.WithContext(auth.WithClaims(req.Context(), auth.Claims{UserID: 1, Username: "admin", Role: "admin"}))
	req.Header.Set(priorityClassHeader, "platinum")
	rec := httptest.NewRecorder()
	rig.p.PlaygroundHandler(nil)(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "unknown priority class") {
		t.Fatalf("unknown class to an unserved model = %d %s", rec.Code, rec.Body)
	}
}

// secondTenantServesS gives tenant 2 an account and its own s, like the
// rig's, running: a playground routes only within the signed-in account's
// tenant (ADR 0099 decision 4), so another tenant's caller asks for its
// own. It returns the account.
func (r *priorityRig) secondTenantServesS(t *testing.T, ours *store.Deployment) *store.User {
	t.Helper()
	if err := r.st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	carol, _, err := r.st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := createDeployment(r.st, &store.Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "s", ModelID: ours.ModelID, NodeID: ours.NodeID, ServedName: "s", Engine: "sglang", State: "active", PriorityScheduling: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.CreateInstance(&store.Instance{UUID: "their-s-instance", DeploymentID: theirs.ID, NodeID: ours.NodeID, State: proto.InstRunning, APIPort: 30010, Ports: "[30000]",
		DesiredStateJSON: `{"argv":["python","-m","sglang.launch_server","--enable-priority-scheduling","--default-priority-value","0"]}`}); err != nil {
		t.Fatal(err)
	}
	r.p.routes.rebuild()
	return carol
}
