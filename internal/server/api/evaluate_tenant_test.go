package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestEvaluateOfAnotherTenantsDeployment ./internal/server/api/

// The deploy form previews an edit by naming the deployment (deployment_id).
// One of another tenant is previewed as a missing one is (ADR 0099 decision
// 6): the answer is the same, so it neither builds on that deployment's
// stored launch nor sets its cards aside.
func TestEvaluateOfAnotherTenantsDeploymentAnswersAsAMissingOne(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	modelID := automaticPlacementModel(t, st)
	router, token := kunlunRouter(t, st)
	status, body := callRouter(t, router, token, http.MethodPost, "/api/v1/deployments", fmt.Sprintf(
		`{"name":"edit-eager","model_id":%d,"engine":"vllm","image":"example/vllm:test","node_uuid":"auto-big","quick_params":{"enforce_eager":false}}`, modelID))
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, body)
	}
	var dep dto.Deployment
	if err := json.Unmarshal([]byte(body), &dep); err != nil {
		t.Fatal(err)
	}
	status, body = callRouter(t, router, token, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/draft", dep.ID), "")
	if status != http.StatusOK {
		t.Fatalf("draft = %d %s", status, body)
	}
	var draft dto.DeploymentDraft
	if err := json.Unmarshal([]byte(body), &draft); err != nil {
		t.Fatal(err)
	}
	// The stored base makes the restated Off an untouched field of an edit;
	// without it the two fields conflict.
	draft.Deployment.ExtraArgs = "--enforce-eager"
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	carol, _, err := st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	evaluate := func(claims auth.Claims, id uint) string {
		t.Helper()
		raw, err := json.Marshal(dto.EvaluateRequest{DeployRequest: draft.Deployment, DeploymentID: id})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/evaluate", strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.evaluate(rec, as(r, claims))
		if rec.Code != http.StatusOK {
			t.Fatalf("evaluate %d = %d %s", id, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	admin := auth.Claims{UserID: 1, Username: "admin", Role: auth.RoleAdmin, TenantID: uint(store.DefaultTenantID)}
	theirAdmin := auth.Claims{UserID: carol.ID, Username: "carol", Role: auth.RoleAdmin, TenantID: 2}
	ownRaw := evaluate(admin, dep.ID)
	var own dto.EvaluateResponse
	if err := json.Unmarshal([]byte(ownRaw), &own); err != nil || !own.OK {
		t.Fatalf("the owning tenant's edit preview = %+v (%v), want it built on the stored launch", own, err)
	}
	missing := evaluate(theirAdmin, 999999)
	if missing == ownRaw {
		t.Fatalf("the preview of a missing deployment is the owner's edit preview, so the fixture cannot tell them apart:\n%s", missing)
	}
	if other := evaluate(theirAdmin, dep.ID); other != missing {
		t.Fatalf("tenant 2 previewing tenant 1's deployment:\n%s\nwant the answer for a missing one:\n%s", other, missing)
	}
}
