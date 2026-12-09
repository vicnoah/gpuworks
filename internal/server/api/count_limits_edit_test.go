package api

import (
	"net/http"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// An edit that launches replicas is judged as a scale or a start is: more
// replicas on a running deployment, or a start of a stopped one, past the
// tenant's cards is 409 LIMIT_EXCEEDED with the figures and the owner's
// notice, and writes nothing; fewer replicas, and an edit saved on a
// stopped deployment without a start, are never refused.
//
//	go test -tags tenantguard -run '^TestCountLimitsJudgeTheReplicasAnEditLaunches$' ./internal/server/api/
func TestCountLimitsJudgeTheReplicasAnEditLaunches(t *testing.T) {
	h, st := automaticPlacementFixture(t)
	dep := editableDeployment(t, h, automaticPlacementModel(t, st))
	limits := newFakeCountLimits()
	h.d.Extensions.CountLimits = limits
	const refusal = `{"code":"LIMIT_EXCEEDED","error":"the tenant's limit of 4 cards is reached: 5 held, 1 more asked",` +
		`"params":{"asked":1,"dimension":"cards","level":"tenant","limit":4,"notice":{"code":"ACME_SHARE","params":{"plan":"basic"}},"used":5}}`

	draft, _ := getDraft(t, h, dep.ID)
	more := draft.Deployment
	more.Replicas = 3
	status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: more, BaseRevision: draft.Revision, Apply: string(store.EditApplyNone)}, false)
	if status != http.StatusConflict || strings.TrimSpace(body) != refusal {
		t.Fatalf("one more replica = %d %s, want 409 %s", status, body, refusal)
	}
	if row := mustDeployment(t, st, dep.ID); row.Replicas != 2 {
		t.Fatalf("a refused edit wrote %d replicas", row.Replicas)
	}
	fewer := draft.Deployment
	fewer.Replicas = 1
	if status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: fewer, BaseRevision: draft.Revision, Apply: string(store.EditApplyNone)}, false); status != http.StatusOK {
		t.Fatalf("fewer replicas over the limit = %d %s", status, body)
	}

	if err := st.SetDeploymentState(dep.ID, store.DeployStopped); err != nil {
		t.Fatal(err)
	}
	draft, _ = getDraft(t, h, dep.ID)
	saved := draft.Deployment
	saved.Replicas = 4
	if status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: saved, BaseRevision: draft.Revision}, false); status != http.StatusOK {
		t.Fatalf("saving a stopped deployment's edit = %d %s", status, body)
	}
	draft, _ = getDraft(t, h, dep.ID)
	status, body = putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision, Start: true}, false)
	if status != http.StatusConflict || !strings.Contains(body, `"code":"LIMIT_EXCEEDED"`) || !strings.Contains(body, `"asked":4`) {
		t.Fatalf("starting four replicas = %d %s, want 409 asking 4 cards", status, body)
	}
	if row := mustDeployment(t, st, dep.ID); row.State != store.DeployStopped {
		t.Fatalf("a refused start left the deployment %s", row.State)
	}
}
