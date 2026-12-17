package api

import (
	"net/http"
	"strconv"
	"sync"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/countlimit"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// fakeCountLimits is what the app hands the API: tenant 1 limited to four
// A100 cards (holding five after a lowered limit) and three deployments,
// answering the writes as countlimit.Counter does from those figures, and
// recording which tenants were asked about.
type fakeCountLimits struct {
	mu      sync.Mutex
	unread  bool
	limits  map[uint][]dto.CountLimit
	asked   []uint
	checked []countlimit.Ask
}

func newFakeCountLimits() *fakeCountLimits {
	return &fakeCountLimits{limits: map[uint][]dto.CountLimit{1: {
		{Dimension: "cards", Level: "tenant", Limit: 4, Used: 5, OverBy: 1, Notice: &dto.CountLimitNotice{Code: "ACME_SHARE", Params: map[string]any{"plan": "basic"}}},
		{Dimension: "deployments", Level: "tenant", Limit: 3, Used: 1, Available: 2},
	}}}
}

func (f *fakeCountLimits) Limited(tenant uint) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.limits[tenant] != nil
}

// Check refuses any card past the cards limit, which five held already
// passes, as the counter does; a write asking no card passes.
func (f *fakeCountLimits) Check(tenant uint, a countlimit.Ask) *countlimit.Refusal {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checked = append(f.checked, a)
	if tenant != 1 || a.Cards == 0 {
		return nil
	}
	return &countlimit.Refusal{Limit: countlimit.Limit{Tenant: 1, Dimension: countlimit.Cards, Max: 4,
		Notice: &countlimit.Notice{Code: "ACME_SHARE", Params: map[string]any{"plan": "basic"}}}, Used: 5, Asked: a.Cards}
}

func (f *fakeCountLimits) DeploymentsCap(tenant uint) (countlimit.Limit, bool) {
	if tenant != 1 {
		return countlimit.Limit{}, false
	}
	return countlimit.Limit{Tenant: 1, Dimension: countlimit.Deployments, Max: 3}, true
}

func (f *fakeCountLimits) TenantLimits(tenant uint) ([]dto.CountLimit, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, tenant)
	if f.unread {
		return nil, false
	}
	return f.limits[tenant], true
}

func countLimitsRig(t *testing.T, limits CountLimits) *dynamicRig {
	t.Helper()
	return newDynamicRig(t, nil, func(d *Deps) {
		if limits != nil {
			d.Extensions.CountLimits = limits
		}
	})
}

// GET /api/v1/limits shows the caller's tenant's limits as the server
// computed them, the same to an administrator, a member and a platform
// token; refuses an anonymous caller; is a GET only; and says when the
// usage is still being counted. A server without limits answers an empty
// list.
//
//	go test -tags tenantguard -run 'TestCountLimitsRoute|TestCountLimitsRefuse' ./internal/server/api/
func TestCountLimitsRouteShowsTheTenantsLimits(t *testing.T) {
	limits := newFakeCountLimits()
	rig := countLimitsRig(t, limits)
	const want = `{"limits":[{"dimension":"cards","level":"tenant","limit":4,"used":5,"available":0,"over_by":1,"notice":{"code":"ACME_SHARE","params":{"plan":"basic"}}},` +
		`{"dimension":"deployments","level":"tenant","limit":3,"used":1,"available":2,"over_by":0}]}`
	for name, bearer := range map[string]string{"admin": rig.session, "member": rig.member, "read token": rig.read} {
		rec := rig.do(bearer, http.MethodGet, "/api/v1/limits", "")
		if rec.Code != http.StatusOK || rec.Body.String() != want+"\n" {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if len(limits.asked) != 3 || limits.asked[0] != 1 || limits.asked[1] != 1 || limits.asked[2] != 1 {
		t.Fatalf("tenants asked = %v, want the default tenant each time", limits.asked)
	}
	// A second tenant's member reads its own tenant's limits, never the
	// default tenant's.
	if err := rig.st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	second := store.User{TenantID: 2, Username: "second-member", Role: "user"}
	if err := rig.st.DB().Create(&second).Error; err != nil {
		t.Fatal(err)
	}
	secondToken, _, err := rig.st.InTenant(2).CreatePlatformToken(second.ID, "second-read", store.PlatformTokenRead, nil)
	if err != nil {
		t.Fatal(err)
	}
	limits.mu.Lock()
	limits.limits[2] = []dto.CountLimit{{Dimension: "deployments", Level: "tenant", Limit: 1, Used: 0, Available: 1}}
	limits.mu.Unlock()
	const wantSecond = `{"limits":[{"dimension":"deployments","level":"tenant","limit":1,"used":0,"available":1,"over_by":0}]}`
	if rec := rig.do(secondToken, http.MethodGet, "/api/v1/limits", ""); rec.Code != http.StatusOK || rec.Body.String() != wantSecond+"\n" {
		t.Fatalf("tenant 2's member: %d %s", rec.Code, rec.Body)
	}
	if last := limits.asked[len(limits.asked)-1]; last != 2 {
		t.Fatalf("tenant asked for tenant 2's member = %d, want 2", last)
	}
	if rec := rig.do("", http.MethodGet, "/api/v1/limits", ""); rec.Code != http.StatusUnauthorized || codeOfBody(rec) != "AUTHENTICATION_REQUIRED" {
		t.Fatalf("anonymous: %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(rig.session, http.MethodPost, "/api/v1/limits", `{}`); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(rig.session, http.MethodGet, "/api/v1/limits/cards", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("a path under it: %d %s", rec.Code, rec.Body)
	}
	limits.mu.Lock()
	limits.unread = true
	limits.mu.Unlock()
	rec := rig.do(rig.member, http.MethodGet, "/api/v1/limits", "")
	if rec.Code != http.StatusServiceUnavailable || codeOfBody(rec) != "COUNT_LIMITS_NOT_READ" || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("before the first count: %d %s %q", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
	}
	none := countLimitsRig(t, nil)
	if rec := none.do(none.member, http.MethodGet, "/api/v1/limits", ""); rec.Code != http.StatusOK || rec.Body.String() != `{"limits":[]}`+"\n" {
		t.Fatalf("without limits: %d %s", rec.Code, rec.Body)
	}
}

// Scaling up and starting a stopped deployment past the tenant's limits are
// 409 LIMIT_EXCEEDED with the figures and the owner's notice, and change
// nothing; scaling down is never refused, even over a lowered limit.
func TestCountLimitsRefuseScaleAndStartOverTheWire(t *testing.T) {
	limits := newFakeCountLimits()
	rig := countLimitsRig(t, limits)
	dep, err := rig.st.InTenant(store.DefaultTenantID).CreateDeploymentWithRequirements(&store.Deployment{Name: "chat", ServedName: "chat", Engine: "vllm",
		Placement: `{"tp":2}`, Replicas: 2, State: store.DeployActive, OwnerAccountID: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatUint(uint64(dep.ID), 10)
	const refusal = `{"code":"LIMIT_EXCEEDED","error":"the tenant's limit of 4 cards is reached: 5 held, 2 more asked",` +
		`"params":{"asked":2,"dimension":"cards","level":"tenant","limit":4,"notice":{"code":"ACME_SHARE","params":{"plan":"basic"}},"used":5}}` + "\n"
	for name, bearer := range map[string]string{"admin": rig.session, "member": rig.member} {
		rec := rig.do(bearer, http.MethodPut, "/api/v1/deployments/"+id+"/replicas", `{"replicas":3}`)
		if rec.Code != http.StatusConflict || rec.Body.String() != refusal {
			t.Fatalf("%s scale up: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := rig.do("", http.MethodPut, "/api/v1/deployments/"+id+"/replicas", `{"replicas":3}`); rec.Code != http.StatusUnauthorized || codeOfBody(rec) != "AUTHENTICATION_REQUIRED" {
		t.Fatalf("anonymous scale up: %d %s", rec.Code, rec.Body)
	}
	if got, _ := rig.st.GetDeployment(dep.ID); got.Replicas != 2 {
		t.Fatalf("a refused scale wrote %d replicas", got.Replicas)
	}
	if rec := rig.do(rig.session, http.MethodPut, "/api/v1/deployments/"+id+"/replicas", `{"replicas":1}`); rec.Code != http.StatusOK {
		t.Fatalf("scale down over the limit: %d %s", rec.Code, rec.Body)
	}
	if err := rig.st.SetDeploymentState(dep.ID, store.DeployStopped); err != nil {
		t.Fatal(err)
	}
	rec := rig.do(rig.member, http.MethodPost, "/api/v1/deployments/"+id+"/start", "")
	if rec.Code != http.StatusConflict || codeOfBody(rec) != "LIMIT_EXCEEDED" {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	if got, _ := rig.st.GetDeployment(dep.ID); got.State != store.DeployStopped {
		t.Fatalf("a refused start left the deployment %s", got.State)
	}
}
