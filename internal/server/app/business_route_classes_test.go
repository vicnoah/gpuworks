package app

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// The business a member's public listener takes, by class: each class has
// the requests that stand for it, each one a route of the router
// (TestBusinessRouteClassRequestsAreRoutes). A member that does not serve
// business must refuse every one of them before a handler runs
// (business_route_class_refusal_test.go, ADR 0109 decision 3).

// routeClass is one class of business.
type routeClass struct {
	name     string
	requests []classRequest
}

// classRequest is one request that stands for a class.
type classRequest struct {
	name, method, path, body string
	// credential is what the request authenticates with.
	credential string
	header     map[string]string
	// route is the line of the route inventory the request resolves to,
	// without its annotations: "METHOD /pattern".
	route string
}

// The credentials a class request carries.
const (
	credentialNone    = ""
	credentialSession = "session"     // the administrator's console session
	credentialKey     = "api key"     // an API key the store issued
	credentialBadKey  = "unknown key" // a key no store issued
)

const (
	inferenceBody = `{"model":"route-class-model","messages":[{"role":"user","content":"hi"}]}`
	streamBody    = `{"model":"route-class-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`
)

// largeBody is a request body of 1 MiB, so a refusal is not an artefact of a
// small body.
var largeBody = `{"model":"route-class-model","prompt":"` + strings.Repeat("x", 1<<20) + `"}`

var websocketUpgrade = map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13",
	"Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="}

// consoleNavigation is the request a browser sends when it opens the console.
var consoleNavigation = classRequest{name: "console page", method: http.MethodGet, path: "/", header: map[string]string{"Accept": "text/html"}, route: "GET /*"}

var businessRouteClasses = []routeClass{
	{name: "inference streaming", requests: []classRequest{
		{name: "chat stream", method: http.MethodPost, path: "/v1/chat/completions", body: streamBody, credential: credentialKey,
			header: map[string]string{"Accept": "text/event-stream"}, route: "POST /v1/*"},
	}},
	{name: "inference embeddings and rerank", requests: []classRequest{
		{name: "embeddings", method: http.MethodPost, path: "/v1/embeddings", body: `{"model":"route-class-model","input":"hi"}`, credential: credentialKey, route: "POST /v1/*"},
		{name: "rerank", method: http.MethodPost, path: "/v1/rerank", body: `{"model":"route-class-model","query":"q","documents":["d"]}`, credential: credentialKey, route: "POST /v1/*"},
	}},
	{name: "inference multimodal and large bodies", requests: []classRequest{
		{name: "image generation, 1 MiB body", method: http.MethodPost, path: "/v1/images/generations", body: largeBody, credential: credentialKey, route: "POST /v1/*"},
		{name: "speech", method: http.MethodPost, path: "/v1/audio/speech", body: `{"model":"route-class-model","input":"hi","voice":"v"}`, credential: credentialKey, route: "POST /v1/*"},
	}},
	{name: "inference realtime", requests: []classRequest{
		{name: "realtime upgrade", method: http.MethodGet, path: "/v1/realtime?model=route-class-model", credential: credentialKey, header: websocketUpgrade, route: "GET /v1/*"},
	}},
	{name: "inference model list", requests: []classRequest{
		{name: "models", method: http.MethodGet, path: "/v1/models", credential: credentialKey, route: "GET /v1/*"},
	}},
	{name: "batch API", requests: []classRequest{
		{name: "v1 batch", method: http.MethodPost, path: "/v1/batches", body: `{"input_file_id":"file-route-class","endpoint":"/v1/chat/completions","completion_window":"24h"}`, credential: credentialKey, route: "POST /v1/*"},
		{name: "v1 files", method: http.MethodGet, path: "/v1/files", credential: credentialKey, route: "GET /v1/*"},
		{name: "console batches", method: http.MethodGet, path: "/api/v1/batches", credential: credentialSession, route: "GET /api/v1/batches"},
	}},
	{name: "wake on request", requests: []classRequest{
		{name: "completion to a sleeping model", method: http.MethodPost, path: "/v1/completions", body: `{"model":"route-class-model","prompt":"hi"}`, credential: credentialKey, route: "POST /v1/*"},
	}},
	{name: "playground", requests: []classRequest{
		{name: "playground chat", method: http.MethodPost, path: "/api/v1/playground/v1/chat/completions", body: inferenceBody, credential: credentialSession, route: "POST /api/v1/playground/v1/*"},
		{name: "playground models", method: http.MethodGet, path: "/api/v1/playground/models", credential: credentialSession, route: "GET /api/v1/playground/models"},
	}},
	{name: "gateway authentication", requests: []classRequest{
		// Refused before authentication: never a 401.
		{name: "unknown key", method: http.MethodPost, path: "/v1/chat/completions", body: inferenceBody, credential: credentialBadKey, route: "POST /v1/*"},
		{name: "no key", method: http.MethodGet, path: "/v1/models", route: "GET /v1/*"},
	}},
	{name: "Kubernetes and Slurm enrolment", requests: []classRequest{
		{name: "slurm enroll", method: http.MethodPost, path: "/api/v1/slurm/enroll", body: `{}`, route: "POST /api/v1/slurm/enroll"},
		{name: "slurm gpu nodes", method: http.MethodPost, path: "/api/v1/slurm/gpu-nodes", body: `{}`, route: "POST /api/v1/slurm/gpu-nodes"},
		{name: "slurm setup script", method: http.MethodGet, path: "/slurm/setup.sh", route: "GET /slurm/setup.sh"},
		{name: "kube manifest", method: http.MethodGet, path: "/kube/manifest.yaml", route: "GET /kube/manifest.yaml"},
		{name: "kube clusters", method: http.MethodGet, path: "/api/v1/kube/clusters", credential: credentialSession, route: "GET /api/v1/kube/clusters"},
	}},
	{name: "sign-in and sessions", requests: []classRequest{
		{name: "login", method: http.MethodPost, path: "/api/v1/auth/login", body: `{}`, route: "POST /api/v1/auth/login"},
		{name: "me", method: http.MethodGet, path: "/api/v1/auth/me", credential: credentialSession, route: "GET /api/v1/auth/me"},
		{name: "sign-in options", method: http.MethodGet, path: "/api/v1/auth/sign-in-options", route: "GET /api/v1/auth/sign-in-options"},
		{name: "password", method: http.MethodPost, path: "/api/v1/auth/password", body: `{}`, credential: credentialSession, route: "POST /api/v1/auth/password"},
	}},
	{name: "settings singletons", requests: []classRequest{
		{name: "setting", method: http.MethodPut, path: "/api/v1/settings/gateway_timeout_seconds", body: `{"value":"30"}`, credential: credentialSession, route: "PUT /api/v1/settings/{key}"},
		{name: "security settings", method: http.MethodPatch, path: "/api/v1/security/settings", body: `{}`, credential: credentialSession, route: "PATCH /api/v1/security/settings"},
		{name: "branding", method: http.MethodPatch, path: "/api/v1/branding", body: `{}`, credential: credentialSession, route: "PATCH /api/v1/branding"},
	}},
	{name: "member-local configuration", requests: []classRequest{
		{name: "listen", method: http.MethodPut, path: "/api/v1/server/listen", body: `{}`, credential: credentialSession, route: "PUT /api/v1/server/listen"},
		{name: "outbound policy", method: http.MethodPut, path: "/api/v1/server/outbound-policy", body: `{}`, credential: credentialSession, route: "PUT /api/v1/server/outbound-policy"},
		{name: "data retention", method: http.MethodPut, path: "/api/v1/data-retention", body: `{}`, credential: credentialSession, route: "PUT /api/v1/data-retention"},
	}},
	{name: "resource catalogues", requests: []classRequest{
		{name: "models", method: http.MethodGet, path: "/api/v1/models", credential: credentialSession, route: "GET /api/v1/models"},
		{name: "model create", method: http.MethodPost, path: "/api/v1/models", body: `{"name":"route-class-model"}`, credential: credentialSession, route: "POST /api/v1/models"},
		{name: "priority class create", method: http.MethodPost, path: "/api/v1/priority-classes", body: `{"name":"route-class"}`, credential: credentialSession, route: "POST /api/v1/priority-classes"},
		{name: "engines", method: http.MethodGet, path: "/api/v1/engines", credential: credentialSession, route: "GET /api/v1/engines"},
	}},
	{name: "keys and tokens", requests: []classRequest{
		{name: "api key create", method: http.MethodPost, path: "/api/v1/apikeys", body: `{"name":"route-class"}`, credential: credentialSession, route: "POST /api/v1/apikeys"},
		{name: "platform token create", method: http.MethodPost, path: "/api/v1/platform-tokens", body: `{"name":"route-class"}`, credential: credentialSession, route: "POST /api/v1/platform-tokens"},
		{name: "ssh key rotate", method: http.MethodPost, path: "/api/v1/ssh-key/rotate", credential: credentialSession, route: "POST /api/v1/ssh-key/rotate"},
	}},
	{name: "replicated material writes", requests: []classRequest{
		{name: "server package upload", method: http.MethodPost, path: "/api/v1/updates/server/upload", body: "package", credential: credentialSession,
			header: map[string]string{"Content-Type": "application/octet-stream"}, route: "POST /api/v1/updates/server/upload"},
		{name: "plugin package install", method: http.MethodPost, path: "/api/v1/plugins/install", body: "package", credential: credentialSession,
			header: map[string]string{"Content-Type": "application/octet-stream"}, route: "POST /api/v1/plugins/install"},
	}},
	{name: "plugins", requests: []classRequest{
		{name: "plugins", method: http.MethodGet, path: "/api/v1/plugins", credential: credentialSession, route: "GET /api/v1/plugins"},
		{name: "plugin enable", method: http.MethodPost, path: "/api/v1/plugins/route-class/enable", credential: credentialSession, route: "POST /api/v1/plugins/{id}/enable"},
		{name: "plugin metrics", method: http.MethodGet, path: "/api/v1/metrics/plugins", credential: credentialSession, route: "GET /api/v1/metrics/plugins"},
	}},
	{name: "server upgrade and restart", requests: []classRequest{
		{name: "server upgrade", method: http.MethodPost, path: "/api/v1/updates/server", body: `{}`, credential: credentialSession, route: "POST /api/v1/updates/server"},
		{name: "server restart", method: http.MethodPost, path: "/api/v1/server/restart", credential: credentialSession, route: "POST /api/v1/server/restart"},
		{name: "updates", method: http.MethodGet, path: "/api/v1/updates", credential: credentialSession, route: "GET /api/v1/updates"},
	}},
	{name: "experience environment", requests: []classRequest{
		{name: "experience", method: http.MethodGet, path: "/api/v1/experience", credential: credentialSession, route: "GET /api/v1/experience"},
		{name: "experience reset", method: http.MethodPost, path: "/api/v1/experience/reset", credential: credentialSession, route: "POST /api/v1/experience/reset"},
	}},
	{name: "console reads", requests: []classRequest{
		{name: "dashboard", method: http.MethodGet, path: "/api/v1/dashboard/summary", credential: credentialSession, route: "GET /api/v1/dashboard/summary"},
		{name: "events", method: http.MethodGet, path: "/api/v1/events", credential: credentialSession, header: map[string]string{"Accept": "text/event-stream"}, route: "GET /api/v1/events"},
		{name: "notices", method: http.MethodGet, path: "/api/v1/notices", credential: credentialSession, route: "GET /api/v1/notices"},
		{name: "console manifest", method: http.MethodGet, path: "/api/v1/console/manifest", credential: credentialSession, route: "GET /api/v1/console/manifest"},
		consoleNavigation,
	}},
	{name: "diagnostics", requests: []classRequest{
		{name: "bundle create", method: http.MethodPost, path: "/api/v1/diagnostics/bundles", body: `{}`, credential: credentialSession, route: "POST /api/v1/diagnostics/bundles"},
		{name: "debug session", method: http.MethodPost, path: "/api/v1/diagnostics/debug-session", body: `{}`, credential: credentialSession, route: "POST /api/v1/diagnostics/debug-session"},
	}},
	{name: "assistant", requests: []classRequest{
		{name: "ask", method: http.MethodPost, path: "/api/v1/ai/ask", body: `{"question":"hi"}`, credential: credentialSession, route: "POST /api/v1/ai/ask"},
		{name: "available", method: http.MethodGet, path: "/api/v1/ai/available", credential: credentialSession, route: "GET /api/v1/ai/available"},
	}},
	{name: "MCP", requests: []classRequest{
		{name: "mcp initialize", method: http.MethodPost, path: "/api/v1/mcp", body: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, credential: credentialSession,
			header: map[string]string{"Accept": "application/json, text/event-stream"}, route: "POST /api/v1/mcp"},
		{name: "mcp status", method: http.MethodGet, path: "/api/v1/mcp/status", credential: credentialSession, route: "GET /api/v1/mcp/status"},
	}},
	{name: "estimates", requests: []classRequest{
		{name: "model fit", method: http.MethodGet, path: "/api/v1/ai/models/1/fit", credential: credentialSession, route: "GET /api/v1/ai/models/{id}/fit"},
		{name: "deployment preflight", method: http.MethodPost, path: "/api/v1/deployments/preflight", body: `{}`, credential: credentialSession, route: "POST /api/v1/deployments/preflight"},
	}},
	{name: "licence checks", requests: []classRequest{
		{name: "licence status", method: http.MethodGet, path: "/api/v1/x/license/status", credential: credentialSession, route: "GET /api/v1/x/license/status"},
		{name: "licence coverage", method: http.MethodGet, path: "/api/v1/x/license/coverage", credential: credentialSession, route: "GET /api/v1/x/license/coverage"},
	}},
	{name: "licence request and import", requests: []classRequest{
		{name: "request code", method: http.MethodGet, path: "/api/v1/x/license/request-code", credential: credentialSession, route: "GET /api/v1/x/license/request-code"},
		{name: "import", method: http.MethodPost, path: "/api/v1/x/license/import", body: "licence", credential: credentialSession,
			header: map[string]string{"Content-Type": "application/octet-stream"}, route: "POST /api/v1/x/license/import"},
	}},
}

// licenceRoutes stands in for four routes of the enterprise build's license
// module, which this repository does not have: the same methods, patterns,
// access and actions, with handlers that answer 204. The class requests
// that reach them are checked against this stand-in, not against the
// enterprise build.
type licenceRoutes struct{}

func (licenceRoutes) Name() string { return "license" }

func (licenceRoutes) Routes(m api.Mounter) {
	for _, route := range []struct{ method, pattern, action string }{
		{http.MethodGet, "/x/license/status", "license.status"},
		{http.MethodPost, "/x/license/import", "license.import"},
		{http.MethodGet, "/x/license/request-code", "license.request_code"},
		{http.MethodGet, "/x/license/coverage", "license.coverage"},
	} {
		m.Handle(api.RouteSpec{Method: route.method, Pattern: route.pattern, Access: api.AccessAdmin, Action: route.action, Community: true}, noContent)
	}
}

// routerMiss reports the router's own answer to a request no route takes:
// the status text, plain or in the management API's coded shape.
func routerMiss(status int, body string) bool {
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		return false
	}
	text := http.StatusText(status)
	code := "NOT_FOUND"
	if status == http.StatusMethodNotAllowed {
		code = "METHOD_NOT_ALLOWED"
	}
	return body == text+"\n" || body == `{"code":"`+code+`","error":"`+text+`"}`+"\n"
}

var noContent = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

// withEveryBusinessMount gives d every mount the class requests reach that
// it lacks: the ones the core registers only when it is there, as the route
// inventory's own test gives them, and the licence stand-in.
func withEveryBusinessMount(d *api.Deps) {
	for _, mount := range []*http.Handler{&d.ProxyV1, &d.PlaygroundV1, &d.UIHandler} {
		if *mount == nil {
			*mount = noContent
		}
	}
	if d.AgentConnect == nil {
		d.AgentConnect = noContent
	}
	if d.InstallSh == nil {
		d.InstallSh = noContent
	}
	d.Extensions.Extensions = append(d.Extensions.Extensions, licenceRoutes{})
}

// Every class request is a route of the router and resolves to the route it
// names, so a renamed or removed route fails here rather than leaving a class
// with a request that reaches nothing.
//
//	CGO_ENABLED=0 go test ./internal/server/app -count=1 -run '^TestBusinessRouteClassRequestsAreRoutes$'
func TestBusinessRouteClassRequestsAreRoutes(t *testing.T) {
	var d api.Deps
	withEveryBusinessMount(&d)
	router := api.Router(d)
	inventory, err := api.RouteInventory(router)
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{}
	for _, line := range inventory {
		route, _, _ := strings.Cut(line, " [")
		routes[route] = true
	}
	mux, ok := router.(chi.Routes)
	if !ok {
		t.Fatalf("the router is a %T", router)
	}
	var names []string
	for _, class := range businessRouteClasses {
		if slices.Contains(names, class.name) {
			t.Errorf("class %q is listed twice", class.name)
		}
		names = append(names, class.name)
		if len(class.requests) == 0 {
			t.Errorf("%s has no request", class.name)
		}
		for _, req := range class.requests {
			if !routes[req.route] {
				t.Errorf("%s, %s: %q is not in the route inventory", class.name, req.name, req.route)
			}
			path, _, _ := strings.Cut(req.path, "?")
			if got := req.method + " " + mux.Find(chi.NewRouteContext(), req.method, path); got != req.route {
				t.Errorf("%s, %s: %s %s resolves to %q, want %q", class.name, req.name, req.method, req.path, got, req.route)
			}
		}
	}
	if len(names) != 26 {
		t.Errorf("%d classes, want 26", len(names))
	}
	// routerMiss knows the router's own answers to a request no route
	// takes, and not a route's own 404. Without credentials the router
	// answers an unknown path under /api/v1 with 401 before its 404, so
	// only the 405 of a path that needs none is sent; the codes routerMiss
	// expects are the router's generic ones.
	for status, code := range map[int]string{http.StatusNotFound: "NOT_FOUND", http.StatusMethodNotAllowed: "METHOD_NOT_ALLOWED"} {
		if got := messages.GenericErrorCode(status); got != code {
			t.Errorf("the router's %d code is %q, routerMiss expects %q", status, got, code)
		}
	}
	for _, miss := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodPut, "/api/v1/auth/login", true},
		{http.MethodGet, "/kube/manifest.yaml", false},
		{http.MethodGet, "/slurm/setup.sh", false},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(miss.method, miss.path, nil))
		if got := routerMiss(rec.Code, rec.Body.String()); got != miss.want {
			t.Errorf("%s %s answered %d %q: router miss %t, want %t", miss.method, miss.path, rec.Code, rec.Body.String(), got, miss.want)
		}
	}
}
