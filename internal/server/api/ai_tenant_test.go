package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestAIAskCarriesTheAskersTenant ./internal/server/api/

// A question carries the asker's tenant to the assistant, which reads the
// deployment or instance it names in that tenant only (ADR 0099 decision 6;
// the reading is tested in app's TestAskAboutAnotherTenantsSubjectReadsAsMissing).
// The subject the service did not find in that tenant answers 404, as a
// missing one does.
func TestAIAskCarriesTheAskersTenant(t *testing.T) {
	for _, c := range []struct {
		name   string
		claims auth.Claims
		want   uint
	}{
		{"the default tenant", auth.Claims{UserID: 1, Username: "admin", Role: auth.RoleAdmin}, uint(store.DefaultTenantID)},
		{"another tenant", auth.Claims{UserID: 7, Username: "carol", Role: "user", TenantID: 2}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			ai := &fakeAI{available: true, err: store.ErrNotFound}
			a := &apiHandlers{d: Deps{AI: ai}}
			a.aiAsks.limit = aiAsksPerUser
			r := httptest.NewRequest(http.MethodPost, "/api/v1/ai/ask", strings.NewReader(`{"task":"deployment.unscheduled","deployment_id":3}`))
			r.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			a.aiAsk(rec, as(r, c.claims))
			if ai.req.Tenant != c.want || ai.req.Target.DeploymentID != 3 {
				t.Fatalf("forwarded tenant %d, target %+v; want tenant %d, deployment 3", ai.req.Tenant, ai.req.Target, c.want)
			}
			if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `{"code":"NOT_FOUND","error":"not found"}` {
				t.Fatalf("a subject the service did not find = %d %s, want 404", rec.Code, rec.Body)
			}
		})
	}
}
