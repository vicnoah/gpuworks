package api

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// growthNotice is a limiter's growth refusal, as a module that refuses
// growth over its capacity gives it.
var growthNotice = messages.NewProductError("ACME_OVER_QUOTA", "the counted cards exceed the capacity; new nodes and deployments are refused", map[string]any{"over": 2})

const growthWire = `{"code":"ACME_OVER_QUOTA","error":"the counted cards exceed the capacity; new nodes and deployments are refused","params":{"over":2}}`

// The growth writes are the closed list of ADR 0131 decision 2, each with
// its judgement; every one is a route the server has.
func TestGrowthWritesAreTheDecidedOnes(t *testing.T) {
	want := map[string]platformGrowthJudge{
		"POST /api/v1/deployments":                                  growthAlways,
		"POST /api/v1/deployments/{id}/clone":                       growthAlways,
		"POST /api/v1/deployments/{id}/start":                       growthAlways,
		"POST /api/v1/deployments/{id}/restart":                     growthAlways,
		"POST /api/v1/instances/{uuid}/restart":                     growthAlways,
		"POST /api/v1/deployments/{id}/units/retry":                 growthAlways,
		"POST /api/v1/nodes/{uuid}/evict":                           growthAlways,
		"PUT /api/v1/deployments/{id}/replicas":                     growthInHandler,
		"PUT /api/v1/deployments/{id}":                              growthInHandler,
		"PUT /api/v1/deployments/{id}/pd":                           growthInHandler,
		"PUT /api/v1/nodes/{uuid}/scheduling":                       growthUnlessReducing,
		"PUT /api/v1/nodes/{uuid}/gpus/scheduling":                  growthUnlessReducing,
		"POST /api/v1/nodes":                                        growthAlways,
		"POST /api/v1/nodes/install":                                growthAlways,
		"POST /api/v1/kube/clusters":                                growthAlways,
		"POST /api/v1/kube/clusters/{uuid}/apply":                   growthAlways,
		"POST /api/v1/slurm/clusters":                               growthAlways,
		"POST /api/v1/slurm/clusters/{uuid}/apply":                  growthUnlessDryRun,
		"POST /api/v1/providers/{id}/install":                       growthAlways,
		"POST /api/v1/providers/{id}/instances":                     growthAlways,
		"POST /api/v1/providers/{id}/instances/{externalID}/resize": growthAlways,
		"GET /install.sh":                                           growthAlways,
		"GET /kube/manifest.yaml":                                   growthAlways,
		"GET /slurm/setup.sh":                                       growthAlways,
		"GET /api/v1/kube/clusters/{uuid}/manifest":                 growthAlways,
		"GET /api/v1/slurm/clusters/{uuid}/setup":                   growthAlways,
		"GET /api/v1/slurm/clusters/{uuid}/script":                  growthAlways,
	}
	if !maps.Equal(platformGrowthWrites, want) {
		t.Fatalf("growth writes = %v\nwant %v", platformGrowthWrites, want)
	}
	routes := map[string]bool{}
	for _, route := range inventoryRoutes(t, fullRouter()) {
		routes[route[0]+" "+route[1]] = true
	}
	for key := range platformGrowthWrites {
		if !routes[key] {
			t.Errorf("growth write %s is no route of the server", key)
		}
	}
	// A judged scheduling route reuses the reducing judge.
	for key, judge := range platformGrowthWrites {
		if _, reducing := platformReducingWrites[key]; judge == growthUnlessReducing && (!reducing || platformReducingWrites[key] == nil) {
			t.Errorf("%s is judged as a reduction but has no reducing judge", key)
		}
	}
}

// Growth applies only while Access is Full: read-only and locked answer as
// they do without it, and the refusal is theirs.
func TestGrowthAppliesOnlyWhileFull(t *testing.T) {
	for _, tc := range []struct {
		limit PlatformLimit
		want  *messages.ProductError
	}{
		{PlatformLimit{Access: featuregate.Full}, nil},
		{PlatformLimit{Access: featuregate.Full, Growth: growthNotice}, growthNotice},
		{PlatformLimit{Access: featuregate.ReadOnly, Growth: growthNotice}, platformReadOnlyRefusal},
		{PlatformLimit{Access: featuregate.Locked, Growth: growthNotice}, platformLockedRefusal},
	} {
		if got := tc.limit.Refusal(); got != tc.want {
			t.Errorf("%v refusal = %v, want %v", tc.limit.Access, got, tc.want)
		}
	}
}

// growthRig is the reducing rig's server refusing growth.
func growthRig(t *testing.T) (*reducingRig, *switchLimiter) {
	t.Helper()
	limiter := newSwitchLimiter(featuregate.Full)
	limiter.set(PlatformLimit{Access: featuregate.Full, Growth: growthNotice, Link: "/x/acme"})
	return newLimitedRig(t, limiter), limiter
}

// While the server refuses growth a growth write is refused with the
// limit's code on the wire, an anonymous caller is answered 401 first, a
// judged write is served when it reduces or only checks, and every other
// write reaches its handler and is answered as on an unlimited server.
//
//	go test ./internal/server/api -run '^TestGrowthWritesOnTheWire$' -count=1 -v
func TestGrowthWritesOnTheWire(t *testing.T) {
	r, _ := growthRig(t)
	dep := deploymentsPath + fmt.Sprint(r.dep)
	pd := deploymentsPath + fmt.Sprint(r.pd)
	for _, tc := range []struct {
		name, bearer, method, path, body string
		status                           int
		wire                             string
	}{
		{"an anonymous new deployment", "", http.MethodPost, "/api/v1/deployments", `{}`, 401, signInWire},
		{"an anonymous growth", "", http.MethodPut, dep + "/replicas", `{"replicas":9}`, 401, signInWire},
		{"a new deployment", r.session, http.MethodPost, "/api/v1/deployments", `{}`, 403, growthWire},
		{"a member's new deployment", r.member, http.MethodPost, "/api/v1/deployments", `{}`, 403, growthWire},
		{"a clone", r.session, http.MethodPost, dep + "/clone", `{}`, 403, growthWire},
		{"a start", r.session, http.MethodPost, dep + "/start", ``, 403, growthWire},
		{"a restart", r.session, http.MethodPost, dep + "/restart", ``, 403, growthWire},
		{"an instance restart", r.session, http.MethodPost, "/api/v1/instances/r-0/restart", ``, 403, growthWire},
		{"a retry", r.session, http.MethodPost, dep + "/units/retry", `{}`, 403, growthWire},
		{"an eviction", r.session, http.MethodPost, "/api/v1/nodes/n1/evict", ``, 403, growthWire},
		{"a new node", r.session, http.MethodPost, "/api/v1/nodes", `{"name":"n2"}`, 403, growthWire},
		{"a node install", r.session, http.MethodPost, "/api/v1/nodes/install", `{}`, 403, growthWire},
		{"a Kubernetes cluster", r.session, http.MethodPost, "/api/v1/kube/clusters", `{}`, 403, growthWire},
		{"a cloud machine", r.session, http.MethodPost, "/api/v1/providers/1/instances", `{}`, 403, growthWire},
		{"a resize", r.session, http.MethodPost, "/api/v1/providers/1/instances/i-1/resize", `{}`, 403, growthWire},
		{"a manifest of a cluster", r.session, http.MethodGet, "/api/v1/kube/clusters/c-1/manifest", ``, 403, growthWire},
		{"a cluster's manifest by token", "", http.MethodGet, "/kube/manifest.yaml?token=t", ``, 403, growthWire},
		{"a Slurm setup", r.session, http.MethodPost, "/api/v1/slurm/clusters/none/apply", `{"dry_run":false}`, 403, growthWire},
		{"a Slurm check reaches its handler", r.session, http.MethodPost, "/api/v1/slurm/clusters/none/apply", `{"dry_run":true}`, 404, ""},
		{"a Slurm apply that says neither", r.session, http.MethodPost, "/api/v1/slurm/clusters/none/apply", `{}`, 403, growthWire},
		{"a growth", r.session, http.MethodPut, dep + "/replicas", `{"replicas":9}`, 403, growthWire},
		{"the same count", r.session, http.MethodPut, dep + "/replicas", `{"replicas":4}`, 403, growthWire},
		{"new replicas placed on a node", r.session, http.MethodPut, dep + "/replicas", `{"replicas":5,"place_on":["n1"]}`, 403, growthWire},
		{"an uncordon", r.session, http.MethodPut, "/api/v1/nodes/n1/scheduling", `{"scheduling":"schedulable"}`, 403, growthWire},
		{"a PD role grown", r.session, http.MethodPut, pd + "/pd", `{"roles":{"decode":{"units":[{"node_uuid":"n1","gpus":[0]},{"node_uuid":"n1","gpus":[0]}]}}}`, 403, growthWire},
		// An edit reaches its handler, which judges it against what is
		// stored: one without its draft's revision is answered as on an
		// unlimited server.
		{"an edit reaches its handler", r.session, http.MethodPut, dep, `{"deployment":{}}`, 400, ""},
		// Writes that are not growth.
		{"a routing policy", r.session, http.MethodPut, dep + "/routing", `{"routing_policy":"least_request"}`, 200, ""},
		{"a shrink", r.session, http.MethodPut, dep + "/replicas", `{"replicas":2}`, 200, ""},
		{"a cordon", r.session, http.MethodPut, "/api/v1/nodes/n1/scheduling", `{"scheduling":"cordoned"}`, 200, ""},
		{"a stop", r.session, http.MethodPost, dep + "/stop", ``, 200, ""},
	} {
		rec := r.do(tc.bearer, tc.method, tc.path, tc.body)
		if rec.Code != tc.status {
			t.Fatalf("%s: %s %s %s = %d %s, want %d", tc.name, tc.method, tc.path, tc.body, rec.Code, rec.Body.String(), tc.status)
		}
		if got := strings.TrimSpace(rec.Body.String()); tc.wire != "" && got != tc.wire {
			t.Errorf("%s: body = %s, want %s", tc.name, got, tc.wire)
		}
	}
	if got := r.replicas(); got != 2 {
		t.Fatalf("replicas = %d, want the shrink's 2", got)
	}
	if got := r.scheduling(); got != store.NodeCordoned {
		t.Fatalf("node scheduling = %q, want cordoned", got)
	}
	if got := mustDeployment(t, r.st, r.dep).RoutingPolicy; got != "least_request" {
		t.Fatalf("routing policy = %q", got)
	}
}

// Growth under a read-only or locked limit changes no answer: a write that
// is not growth is still refused as a change, with that limit's refusal.
func TestGrowthUnderReadOnlyAnswersAsReadOnly(t *testing.T) {
	r, limiter := growthRig(t)
	dep := deploymentsPath + fmt.Sprint(r.dep)
	for _, tc := range []struct {
		access featuregate.Access
		code   string
	}{
		{featuregate.ReadOnly, messages.ErrorPlatformReadOnly},
		{featuregate.Locked, messages.ErrorPlatformLocked},
	} {
		limiter.set(PlatformLimit{Access: tc.access, Growth: growthNotice})
		rec := r.do(r.session, http.MethodPut, dep+"/routing", `{"routing_policy":"least_request"}`)
		if code, _ := errorCodeOf(rec.Body.Bytes()); rec.Code != http.StatusForbidden || code != tc.code {
			t.Fatalf("%v: routing = %d %s, want 403 %s", tc.access, rec.Code, rec.Body, tc.code)
		}
	}
}

// The console manifest reports growth_refused with the growth notice and
// the limit's link while growth is refused, and nothing once it is not.
func TestConsoleManifestShowsGrowthRefused(t *testing.T) {
	r, limiter := growthRig(t)
	rec := r.do(r.session, http.MethodGet, "/api/v1/console/manifest", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(),
		`"platform":{"access":"growth_refused","link":"/x/acme","message":{"code":"ACME_OVER_QUOTA","params":{"over":2},"message":"the counted cards exceed the capacity; new nodes and deployments are refused"}}`) {
		t.Fatalf("manifest = %d %s", rec.Code, rec.Body)
	}
	limiter.set(PlatformLimit{Access: featuregate.Full})
	if rec := r.do(r.session, http.MethodGet, "/api/v1/console/manifest", ""); strings.Contains(rec.Body.String(), `"platform"`) {
		t.Fatalf("an unlimited manifest names a platform: %s", rec.Body)
	}
}

// errorCodeOf is the code of an error body.
func errorCodeOf(body []byte) (string, bool) {
	s := string(body)
	i := strings.Index(s, `"code":"`)
	if i < 0 {
		return "", false
	}
	s = s[i+len(`"code":"`):]
	return s[:strings.IndexByte(s, '"')], true
}
