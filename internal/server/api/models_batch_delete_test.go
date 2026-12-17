package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

type batchDeleteRig struct {
	t             *testing.T
	st            *store.Store
	h             http.Handler
	admin, viewer string
	log           *bytes.Buffer
}

func newBatchDeleteRig(t *testing.T) *batchDeleteRig {
	t.Helper()
	st := managementSessionTestStore(t)
	signer, err := auth.NewTokenSigner("model-batch-delete-secret", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := managementSessionTestToken(t, st, signer, auth.Claims{Username: "admin", Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := managementSessionTestToken(t, st, signer, auth.Claims{Username: "viewer", Role: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	h := Router(Deps{Store: st, AuthSigner: signer, Log: slog.New(slog.NewTextHandler(logs, nil))})
	return &batchDeleteRig{t: t, st: st, h: h, admin: admin, viewer: viewer, log: logs}
}

func (r *batchDeleteRig) do(bearer, method, path, body string) *httptest.ResponseRecorder {
	r.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	return rec
}

func (r *batchDeleteRig) model(source, sourceID, name string) *store.Model {
	r.t.Helper()
	m, err := r.st.UpsertModel(&store.Model{Source: source, SourceID: sourceID, Revision: "main", Name: name})
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

// expect checks a response's status and its body, the literal wire JSON.
func (r *batchDeleteRig) expect(rec *httptest.ResponseRecorder, status int, body string) {
	r.t.Helper()
	if rec.Code != status || strings.TrimSpace(rec.Body.String()) != body {
		r.t.Fatalf("got %d %s\nwant %d %s", rec.Code, strings.TrimSpace(rec.Body.String()), status, body)
	}
}

const batchDeletePath = "/api/v1/models/batch-delete"

// POST /models/batch-delete deletes the models it can and reports every other
// with the code and params DELETE /models/{id} refuses it with: a model a
// stopped deployment keeps, one a node has not confirmed a cache deletion of,
// and one that is not there, which is not a failure. Asked to, the stopped
// deployments go with their model; one line in the server log says who did
// what to which model.
func TestBatchDeleteReportsEveryModelWithTheSingleDeletesCode(t *testing.T) {
	r := newBatchDeleteRig(t)
	a, b := r.model("huggingface", "org/a", "a"), r.model("huggingface", "org/b", "b")
	r.expect(r.do(r.admin, http.MethodPost, batchDeletePath, fmt.Sprintf(`{"ids":[%d,%d,%d]}`, b.ID, a.ID, b.ID)), http.StatusOK,
		fmt.Sprintf(`{"total":2,"deleted":2,"not_found":0,"failed":0,"items":[{"id":%d,"name":"a","status":"deleted"},{"id":%d,"name":"b","status":"deleted"}]}`, a.ID, b.ID))
	if !strings.Contains(r.log.String(), `msg="model batch delete" actor=admin scope=ids`) || !strings.Contains(r.log.String(), fmt.Sprintf(`items=%d:deleted,%d:deleted`, a.ID, b.ID)) {
		t.Fatalf("audit line = %s", r.log)
	}

	kept, pending, free := r.model("huggingface", "org/kept", "kept"), r.model("local", "shard-1", ""), r.model("huggingface", "org/free", "free")
	dep, err := createDeployment(r.st, &store.Deployment{Name: "shell", ServedName: "shell", ModelID: kept.ID, State: store.DeployStopped})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.DB().Create(&store.ModelFile{ModelID: pending.ID, NodeID: 1, StorageID: 1, State: proto.MFDeleting}).Error; err != nil {
		t.Fatal(err)
	}
	inUse := fmt.Sprintf(`{"count":1,"deletable_with_deployments":true,"deployment_count":1,"deployments":[{"id":%d,"instances":0,"name":"shell","state":"stopped"}]}`, dep.ID)
	pendingText := store.ErrCacheDeletionPending.Error()
	r.log.Reset()
	r.expect(r.do(r.admin, http.MethodPost, batchDeletePath, fmt.Sprintf(`{"ids":[%d,%d,%d,%d]}`, free.ID, kept.ID, pending.ID, a.ID)), http.StatusOK,
		fmt.Sprintf(`{"total":4,"deleted":1,"not_found":1,"failed":2,"items":[`+
			`{"id":%d,"status":"not_found"},`+
			`{"id":%d,"name":"kept","status":"failed","code":"MODEL_IN_USE","params":%s,"message":"The model is referenced by a deployment. Delete the related deployments first."},`+
			`{"id":%d,"name":"shard-1","status":"failed","code":"CACHE_DELETION_PENDING","message":%q},`+
			`{"id":%d,"name":"free","status":"deleted"}]}`, a.ID, kept.ID, inUse, pending.ID, pendingText, free.ID))
	if !strings.Contains(r.log.String(), fmt.Sprintf(`items=%d:not_found,%d:failed:MODEL_IN_USE,%d:failed:CACHE_DELETION_PENDING,%d:deleted`, a.ID, kept.ID, pending.ID, free.ID)) {
		t.Fatalf("audit line = %s", r.log)
	}
	// The same refusals as one DELETE /models/{id} each.
	r.expect(r.do(r.admin, http.MethodDelete, fmt.Sprintf("/api/v1/models/%d", kept.ID), ""), http.StatusConflict,
		`{"code":"MODEL_IN_USE","error":"The model is referenced by a deployment. Delete the related deployments first.","params":`+inUse+`}`)
	r.expect(r.do(r.admin, http.MethodDelete, fmt.Sprintf("/api/v1/models/%d", pending.ID), ""), http.StatusConflict,
		fmt.Sprintf(`{"code":"CACHE_DELETION_PENDING","error":%q}`, pendingText))

	r.expect(r.do(r.admin, http.MethodPost, batchDeletePath, fmt.Sprintf(`{"ids":[%d],"delete_stopped_deployments":true}`, kept.ID)), http.StatusOK,
		fmt.Sprintf(`{"total":1,"deleted":1,"not_found":0,"failed":0,"items":[{"id":%d,"name":"kept","status":"deleted","deleted_deployments":[{"id":%d,"name":"shell"}]}]}`, kept.ID, dep.ID))
	if _, err := r.st.GetDeployment(dep.ID); err == nil {
		t.Fatal("the stopped deployment stayed")
	}
}

// The current filter results are what GET /models lists for the same
// filter, evaluated again by the server: a number other than the confirmed
// one does nothing, and a filter the list refuses is refused the same way.
func TestBatchDeleteEvaluatesTheFilterAsTheListDoes(t *testing.T) {
	r := newBatchDeleteRig(t)
	var shards []uint
	for i := range 3 {
		shards = append(shards, r.model("local", fmt.Sprintf("shard-%d", i), "").ID)
	}
	other := r.model("huggingface", "org/shard-keeper", "keeper")
	r.model("local", "whole", "whole")

	rec := r.do(r.admin, http.MethodGet, "/api/v1/models?page=1&page_size=20&source=local&q=shard", "")
	var page struct {
		Total            int `json:"total"`
		BatchDeleteLimit int `json:"batch_delete_limit"`
		Items            []struct {
			ID uint `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.Total != 3 || page.BatchDeleteLimit != batchLimit {
		t.Fatalf("list = %d %s (%v)", rec.Code, rec.Body, err)
	}
	listed := make([]uint, len(page.Items))
	for i, item := range page.Items {
		listed[i] = item.ID
	}
	slices.Sort(listed)

	filter := `"filter":{"q":"shard","source":["local"]}`
	r.expect(r.do(r.admin, http.MethodPost, batchDeletePath, `{`+filter+`,"expected_total":2}`), http.StatusConflict,
		`{"code":"BATCH_SELECTION_CHANGED","error":"the filter matches another number of resources than confirmed; review the list and confirm again","params":{"expected":2,"matched":3}}`)
	for _, id := range shards {
		if _, err := r.st.GetModel(id); err != nil {
			t.Fatalf("a changed selection deleted model %d", id)
		}
	}
	r.expect(r.do(r.admin, http.MethodPost, batchDeletePath, `{"filter":{"source":["nope"]},"expected_total":1}`), http.StatusBadRequest,
		`{"code":"LIST_FILTER_INVALID","error":"unknown source filter \"nope\"","params":{"name":"source","value":"nope"}}`)

	rec = r.do(r.admin, http.MethodPost, batchDeletePath, `{`+filter+`,"expected_total":3}`)
	var result struct {
		Deleted int `json:"deleted"`
		Items   []struct {
			ID     uint   `json:"id"`
			Status string `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK || result.Deleted != 3 {
		t.Fatalf("filter delete = %d %s (%v)", rec.Code, rec.Body, err)
	}
	deleted := make([]uint, len(result.Items))
	for i, item := range result.Items {
		deleted[i] = item.ID
	}
	if !slices.Equal(deleted, listed) || !slices.Equal(deleted, shards) {
		t.Fatalf("deleted %v, the list matched %v", deleted, listed)
	}
	if _, err := r.st.GetModel(other.ID); err != nil {
		t.Fatalf("a model outside the filter went: %v", err)
	}
	if !strings.Contains(r.log.String(), `scope=filter`) || !strings.Contains(r.log.String(), `expected_total=3`) {
		t.Fatalf("audit line = %s", r.log)
	}
	// expected_total guards the count only: the same count over another set
	// (one matching model gone, another arrived) deletes what the filter
	// matches now.
	first, second := r.model("local", "shard-x", "").ID, r.model("local", "shard-y", "").ID
	if _, err := r.st.DeleteModel(first, false, store.PlatformProcess); err != nil {
		t.Fatal(err)
	}
	third := r.model("local", "shard-z", "").ID
	rec = r.do(r.admin, http.MethodPost, batchDeletePath, `{`+filter+`,"expected_total":2}`)
	r.expect(rec, http.StatusOK, fmt.Sprintf(`{"total":2,"deleted":2,"not_found":0,"failed":0,"items":[{"id":%d,"name":"shard-y","status":"deleted"},{"id":%d,"name":"shard-z","status":"deleted"}]}`, second, third))
	// Nothing left to match: an empty scope, not a deletion of nothing.
	r.expect(r.do(r.admin, http.MethodPost, batchDeletePath, `{`+filter+`,"expected_total":0}`), http.StatusBadRequest,
		`{"code":"BATCH_SELECTION_EMPTY","error":"the batch selects nothing"}`)
}

// A request that is no scope is refused as a whole, before anything is
// deleted, and only an administrator may delete models in a batch.
func TestBatchDeleteRefusesARequestThatIsNoScope(t *testing.T) {
	r := newBatchDeleteRig(t)
	m := r.model("huggingface", "org/stays", "stays")
	var tooMany []string
	for i := 1; i <= batchLimit+1; i++ {
		tooMany = append(tooMany, fmt.Sprint(i))
	}
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"empty ids", `{"ids":[]}`, http.StatusBadRequest, `{"code":"BATCH_SELECTION_EMPTY","error":"the batch selects nothing"}`},
		{"no scope", `{}`, http.StatusBadRequest, `{"code":"FIELD_INVALID","error":"give ids or filter","params":{"detail":"ids or filter","field":"ids"}}`},
		{"both scopes", fmt.Sprintf(`{"ids":[%d],"filter":{},"expected_total":1}`, m.ID), http.StatusBadRequest, `{"code":"FIELD_INVALID","error":"give ids or filter, not both","params":{"detail":"ids or filter","field":"filter"}}`},
		{"filter without total", `{"filter":{}}`, http.StatusBadRequest, `{"code":"FIELD_INVALID","error":"a filter needs the expected_total the user confirmed","params":{"detail":"required with filter","field":"expected_total"}}`},
		{"total without filter", fmt.Sprintf(`{"ids":[%d],"expected_total":1}`, m.ID), http.StatusBadRequest, `{"code":"FIELD_INVALID","error":"expected_total goes with a filter","params":{"detail":"only with filter","field":"expected_total"}}`},
		{"zero id", `{"ids":[0]}`, http.StatusBadRequest, `{"code":"FIELD_INVALID","error":"ids must be positive","params":{"detail":"positive integers","field":"ids"}}`},
		{"too many ids", `{"ids":[` + strings.Join(tooMany, ",") + `]}`, http.StatusBadRequest, `{"code":"BATCH_SELECTION_TOO_LARGE","error":"the batch selects more than its limit; narrow the selection","params":{"count":201,"limit":200}}`},
		{"too many filtered", `{"filter":{},"expected_total":201}`, http.StatusBadRequest, `{"code":"BATCH_SELECTION_TOO_LARGE","error":"the batch selects more than its limit; narrow the selection","params":{"count":201,"limit":200}}`},
		{"not JSON", `[`, http.StatusBadRequest, `{"code":"FIELD_INVALID","error":"request body must contain one valid JSON object within the size limit","params":{"detail":"request body must contain one valid JSON object within the size limit","field":"body"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.t = t
			r.expect(r.do(r.admin, http.MethodPost, batchDeletePath, tc.body), tc.status, tc.want)
		})
	}
	r.t = t
	body := fmt.Sprintf(`{"ids":[%d]}`, m.ID)
	if rec := r.do("", http.MethodPost, batchDeletePath, body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d %s", rec.Code, rec.Body)
	}
	if rec := r.do(r.viewer, http.MethodPost, batchDeletePath, body); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"code":"ADMINISTRATOR_REQUIRED"`) {
		t.Fatalf("viewer = %d %s", rec.Code, rec.Body)
	}
	if _, err := r.st.GetModel(m.ID); err != nil {
		t.Fatalf("a refused request deleted the model: %v", err)
	}
}
