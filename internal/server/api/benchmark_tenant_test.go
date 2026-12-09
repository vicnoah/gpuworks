package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestTenantBenchmark ./internal/server/api/

// benchmarkTenants is a benchmark admission fixture with a second tenant and
// its account carol, a finished run with a point in each tenant, and the
// callers of both tenants.
func benchmarkTenants(t *testing.T) (a *benchmarkAdmission, mine, theirs *store.BenchmarkRun, admin, member auth.Claims) {
	t.Helper()
	a = newBenchmarkAdmission(t, "benchmark_tenants")
	if err := a.store.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	carol, _, err := a.store.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	admin = auth.Claims{UserID: 1, Username: "admin", Role: auth.RoleAdmin, TenantID: uint(store.DefaultTenantID)}
	member = auth.Claims{UserID: carol.ID, Username: "carol", Role: auth.RoleAdmin, TenantID: 2}
	for _, c := range []struct {
		tenant store.TenantID
		name   string
		run    **store.BenchmarkRun
	}{{store.DefaultTenantID, "mine", &mine}, {2, "theirs", &theirs}} {
		run, err := a.store.InTenant(c.tenant).CreateBenchmarkRun(&store.BenchmarkRun{Name: c.name, TargetKind: "external", LoadOrigin: "node-" + c.name, State: "done"}, store.BenchmarkConflictStart)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.store.InTenant(c.tenant).UpsertBenchmarkPoint(&store.BenchmarkPoint{RunID: run.ID, Seq: 1, Concurrency: 1, State: "done", Curve: `[{"t":1}]`}); err != nil {
			t.Fatal(err)
		}
		*c.run = run
	}
	return a, mine, theirs, admin, member
}

// A caller lists and reads only its own tenant's benchmark runs (ADR 0099
// decision 6): the list leaves the other tenant's run out, and every by-id
// route answers 404 for it, the cancel and the delete changing nothing.
func TestTenantBenchmarkRunsAreReadInTheCallersTenant(t *testing.T) {
	a, mine, theirs, admin, member := benchmarkTenants(t)
	h := a.handlers
	for _, c := range []struct {
		claims     auth.Claims
		own, other *store.BenchmarkRun
	}{{admin, mine, theirs}, {member, theirs, mine}} {
		name := fmt.Sprintf("tenant %d", c.claims.TenantID)
		rec := httptest.NewRecorder()
		h.listBenchmarks(rec, as(httptest.NewRequest(http.MethodGet, "/api/v1/benchmarks", nil), c.claims))
		if got := listedIDs(t, rec.Body.Bytes()); rec.Code != http.StatusOK || fmt.Sprint(got) != fmt.Sprint([]uint{c.own.ID}) {
			t.Fatalf("%s: GET /benchmarks = %d %v, want only run %d", name, rec.Code, got, c.own.ID)
		}
		own := fmt.Sprint(c.own.ID)
		rec = httptest.NewRecorder()
		h.getBenchmark(rec, as(withURLParam(httptest.NewRequest(http.MethodGet, "/api/v1/benchmarks/"+own, nil), "id", own), c.claims))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"`+c.own.Name+`"`) {
			t.Fatalf("%s: GET its own run = %d %s", name, rec.Code, rec.Body)
		}
		other := fmt.Sprint(c.other.ID)
		for route, serve := range map[string]func(http.ResponseWriter, *http.Request){
			"GET /benchmarks/{id}":                       h.getBenchmark,
			"GET /benchmarks/{id}/curve":                 h.getBenchmarkCurve,
			"GET /benchmarks/{id}/report":                h.downloadBenchmarkReport,
			"GET /benchmarks/{id}/points/{seq}/timeline": h.getBenchmarkRequestTimeline,
			"GET /benchmarks/{id}/points/{seq}/detail":   h.downloadBenchmarkDetail,
			"POST /benchmarks/{id}/cancel":               h.cancelBenchmark,
			"DELETE /benchmarks/{id}":                    h.deleteBenchmark,
		} {
			method, path, _ := strings.Cut(route, " ")
			r := httptest.NewRequest(method, "/api/v1"+strings.ReplaceAll(strings.ReplaceAll(path, "{id}", other), "{seq}", "1"), nil)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("id", other)
			rctx.URLParams.Add("seq", "1")
			r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
			rec := httptest.NewRecorder()
			serve(rec, as(r, c.claims))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s: %s of the other tenant's run = %d %s, want 404", name, route, rec.Code, rec.Body)
			}
		}
		if run, err := a.store.GetBenchmarkRun(c.other.ID); err != nil || run.State != "done" {
			t.Fatalf("%s: the other tenant's run after the refused delete = %+v (%v)", name, run, err)
		}
		if points, err := a.store.InTenant(c.other.TenantID).ListBenchmarkPoints(c.other.ID); err != nil || len(points) != 1 {
			t.Fatalf("%s: the other tenant's points after the refused delete = %+v (%v)", name, points, err)
		}
	}
}

// The conflict check reads every tenant's open runs, so a run of tenant 1
// holds back tenant 2's on the same load origin, but tenant 2's refusal
// does not carry that run's id or name: the place it would take stays
// (ADR 0099 decision 6). Tenant 1's own refusal names its run as before.
// The run a caller creates is its tenant's, with the caller as creator.
func TestTenantBenchmarkConflictRefusalNamesOnlyTheCallersRuns(t *testing.T) {
	a, _, _, admin, member := benchmarkTenants(t)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer endpoint.Close()
	held := a.activeRun(t, store.BenchmarkRun{Name: "held", TargetKind: "external", LoadOrigin: "server"})
	body := fmt.Sprintf(`{"name":"new-run","target_kind":"external","base_url":%q,"model":"m","load_origin":"server","tokenizer_ref":%q,"dataset":{"kind":"random","input_tokens":8,"output_tokens":4},"mode":"grid","search":{"concurrency":[1],"isl":[8],"osl":[4],"requests_per_point_multiplier":1}}`,
		endpoint.URL, benchmarkArtifactTokenizer(t, a.handlers.d.Benchmarks.ArtifactDir))
	create := func(claims auth.Claims, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:1/api/v1/benchmarks", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		a.handlers.createBenchmark(rec, as(req, claims))
		return rec
	}

	rec := create(member, body)
	refusal := decodeBenchmarkRefusal(t, rec)
	if rec.Code != http.StatusConflict || refusal.Code != ErrorBenchmarkServerActive {
		t.Fatalf("tenant 2's create = %d %s, want 409 %s", rec.Code, rec.Body, ErrorBenchmarkServerActive)
	}
	if want := map[string]any{"queue_position": float64(1)}; !reflect.DeepEqual(refusal.Params, want) {
		t.Fatalf("tenant 2 is told %v, want %v", refusal.Params, want)
	}
	if strings.Contains(rec.Body.String(), "held") || strings.Contains(refusal.Error, fmt.Sprint(held.ID)) {
		t.Fatalf("tenant 2's refusal names tenant 1's run: %s", rec.Body)
	}

	rec = create(admin, body)
	refusal = decodeBenchmarkRefusal(t, rec)
	if want := map[string]any{"run_id": float64(held.ID), "run_name": "held", "queue_position": float64(1)}; rec.Code != http.StatusConflict || !reflect.DeepEqual(refusal.Params, want) {
		t.Fatalf("tenant 1's create = %d %v, want 409 with %v", rec.Code, refusal.Params, want)
	}

	// Queued, tenant 2's run stands behind tenant 1's without its name.
	rec = create(member, strings.TrimSuffix(body, "}")+`,"conflict_policy":"queue"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("tenant 2's queued create = %d %s", rec.Code, rec.Body)
	}
	var queued benchmarkDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &queued); err != nil {
		t.Fatal(err)
	}
	if queued.Queue == nil || len(queued.Queue.Blockers) != 1 || queued.Queue.Blockers[0] != (benchmarkBlockerDTO{Kind: "load_origin"}) {
		t.Fatalf("tenant 2's queued run = %+v, want one unnamed blocker", queued.Queue)
	}
	run, err := a.store.InTenant(2).GetBenchmarkRun(queued.ID)
	if err != nil || run.TenantID != 2 || run.CreatedBy != member.UserID {
		t.Fatalf("tenant 2's queued run = %+v (%v), want it in tenant 2 created by carol", run, err)
	}
}
