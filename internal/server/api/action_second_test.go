package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/diagnostics"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/slurmcluster"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The callers every second action is asked for: the default tenant's
// administrator (the platform administrator) and member, and another
// tenant's administrator, whom a platform action is refused.
var (
	platformAdmin = auth.Claims{UserID: 1, Username: "admin", Role: auth.RoleAdmin, TenantID: auth.DefaultTenantID}
	defaultMember = auth.Claims{UserID: 2, Username: "member", Role: "user", TenantID: auth.DefaultTenantID}
	tenantAdmin   = auth.Claims{UserID: 3, Username: "acme-admin", Role: auth.RoleAdmin, TenantID: 2}
)

// wantRefusal checks that rec is the 403 of code, naming action when code
// is ACTION_NOT_ALLOWED.
func wantRefusal(t *testing.T, rec *httptest.ResponseRecorder, code string, action auth.Action) {
	t.Helper()
	got, params := refusalOf(t, rec)
	if rec.Code != http.StatusForbidden || got != code {
		t.Fatalf("%d %s, want 403 %s", rec.Code, rec.Body, code)
	}
	if code == ErrorActionNotAllowed && (params["action"] != action.Name() || len(params) != 1) {
		t.Fatalf("params %v, want the action %s", params, action)
	}
}

// withURLParam is r routed with chi parameter key set to value.
func withURLParam(r *http.Request, key, value string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(key, value)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

// priority_classes.assign for a benchmark: a member keeps the benchmark's
// own ADMINISTRATOR_REQUIRED text, another tenant's administrator is refused
// the platform action, and the platform administrator goes on to the
// class's own rules (here: the run's entry is not the gateway).
func TestBenchmarkPriorityClassAsksTheCeiling(t *testing.T) {
	a := &apiHandlers{}
	choose := func(claims auth.Claims) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		if _, ok := a.benchmarkPriorityClass(rec, requestAs(http.MethodPost, claims), "critical", "direct"); ok {
			t.Fatalf("%+v: a class was kept for a run that does not use the gateway", claims)
		}
		return rec
	}
	rec := choose(platformAdmin)
	if code, _ := refusalOf(t, rec); rec.Code != http.StatusBadRequest || code != ErrorBenchmarkPriorityClassGateway {
		t.Fatalf("platform administrator: %d %s", rec.Code, rec.Body)
	}
	rec = choose(defaultMember)
	wantRefusal(t, rec, ErrorAdministratorRequired, auth.ActionPriorityClassesAssign)
	if !strings.Contains(rec.Body.String(), "only an administrator may choose a request priority class") {
		t.Fatalf("member: %s", rec.Body)
	}
	wantRefusal(t, choose(tenantAdmin), ErrorActionNotAllowed, auth.ActionPriorityClassesAssign)
}

// images.manage for a local image import: asked before the request is
// validated, so a refused caller learns nothing of the path's rules.
func TestLocalImageFetchAsksTheCeiling(t *testing.T) {
	a := &apiHandlers{}
	fetch := func(claims auth.Claims) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		a.fetchImageForNode(rec, requestAs(http.MethodPost, claims), dto.ImageNodeSyncRequest{Source: "local", ArchivePath: "relative.tar"}, "load")
		return rec
	}
	rec := fetch(platformAdmin)
	if code, _ := refusalOf(t, rec); rec.Code != http.StatusBadRequest || code != messages.ErrorImageArchivePathInvalid {
		t.Fatalf("platform administrator: %d %s", rec.Code, rec.Body)
	}
	wantRefusal(t, fetch(defaultMember), ErrorAdministratorRequired, auth.ActionImagesManage)
	wantRefusal(t, fetch(tenantAdmin), ErrorActionNotAllowed, auth.ActionImagesManage)
}

// fakeDoctor records whether the diagnosis may read the node's secrets.
type fakeDoctor struct{ secrets []bool }

func (f *fakeDoctor) Diagnose(_ context.Context, _ string, secrets bool) (diagnostics.DoctorReport, error) {
	f.secrets = append(f.secrets, secrets)
	return diagnostics.DoctorReport{}, nil
}

// nodes.access: a node's view carries its token, and its diagnosis the
// secrets, only for a caller who may take the action.
func TestNodeAccessViewsAskTheCeiling(t *testing.T) {
	rig := newTokenRig(t)
	t.Cleanup(func() { _ = rig.st.Close() })
	node, err := rig.st.RegisterNode("access-node", store.HashToken("access-token"), "access-node")
	if err != nil {
		t.Fatal(err)
	}
	doctor := &fakeDoctor{}
	a := &apiHandlers{d: Deps{Store: rig.st, NodeDoctor: doctor}}
	for _, tc := range []struct {
		claims auth.Claims
		want   bool
	}{{platformAdmin, true}, {defaultMember, false}, {tenantAdmin, false}} {
		rec := httptest.NewRecorder()
		a.getNode(rec, withURLParam(requestAs(http.MethodGet, tc.claims), "uuid", node.UUID))
		if got := strings.Contains(rec.Body.String(), `"token":"`); rec.Code != http.StatusOK || got != tc.want {
			t.Errorf("%+v: node %d token=%t, want %t: %s", tc.claims, rec.Code, got, tc.want, rec.Body)
		}
		rec = httptest.NewRecorder()
		a.nodeDoctor(rec, withURLParam(requestAs(http.MethodPost, tc.claims), "uuid", node.UUID))
		if rec.Code != http.StatusOK || len(doctor.secrets) == 0 || doctor.secrets[len(doctor.secrets)-1] != tc.want {
			t.Errorf("%+v: doctor %d secrets=%v, want %t", tc.claims, rec.Code, doctor.secrets, tc.want)
		}
	}
}

// clusters.manage: the slurm list carries the token-bearing commands only
// for a caller who may manage clusters.
func TestSlurmCommandsFollowTheCeiling(t *testing.T) {
	rig := newTokenRig(t)
	t.Cleanup(func() { _ = rig.st.Close() })
	createSlurm(t, rig, slurmCreateBody)
	a := &apiHandlers{d: Deps{Store: rig.st}, slurm: slurmcluster.New()}
	for _, tc := range []struct {
		claims auth.Claims
		want   bool
	}{{platformAdmin, true}, {defaultMember, false}, {tenantAdmin, false}} {
		rec := httptest.NewRecorder()
		a.listSlurmClusters(rec, requestAs(http.MethodGet, tc.claims))
		if got := strings.Contains(rec.Body.String(), "setup_command"); rec.Code != http.StatusOK || got != tc.want {
			t.Errorf("%+v: %d setup_command=%t, want %t: %s", tc.claims, rec.Code, got, tc.want, rec.Body)
		}
	}
}

// plugins.manage: the console manifest links the page that lifts a platform
// limit only for a caller who may manage plugins.
func TestConsoleManifestLinkFollowsTheCeiling(t *testing.T) {
	limiter := newSwitchLimiter(featuregate.Full)
	limiter.set(PlatformLimit{Access: featuregate.Locked, Link: "/x/acme"})
	a := &apiHandlers{d: Deps{Extensions: ExtensionDeps{Platform: limiter}}}
	for _, tc := range []struct {
		claims auth.Claims
		want   bool
	}{{platformAdmin, true}, {defaultMember, false}, {tenantAdmin, false}} {
		rec := httptest.NewRecorder()
		a.consoleManifest(rec, requestAs(http.MethodGet, tc.claims))
		if got := strings.Contains(rec.Body.String(), `"link":"/x/acme"`); rec.Code != http.StatusOK || got != tc.want {
			t.Errorf("%+v: %d link=%t, want %t: %s", tc.claims, rec.Code, got, tc.want, rec.Body)
		}
	}
}

// canRequest projects the ceiling onto a DTO's action fields (a template's
// can_delete asks templates.manage): another tenant's administrator is not
// offered a platform write, nor is a member an administrator's.
func TestCanRequestAsksTheCeiling(t *testing.T) {
	for _, tc := range []struct {
		claims auth.Claims
		want   bool
	}{{platformAdmin, true}, {defaultMember, false}, {tenantAdmin, false}} {
		if got := canRequest(requestAs(http.MethodGet, tc.claims), auth.ActionTemplatesManage); got != tc.want {
			t.Errorf("%+v: %t, want %t", tc.claims, got, tc.want)
		}
	}
}
