// Package api is the fixture of the route check: one route for each way a
// handler reaches a dependency member (ADR 0126 "验证"), each classified so
// that the check must report it or must stay quiet about it. The expected
// report is in ../../../check_test.go.
package api

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/scripts/sessionreach/testdata/fixture/hub"
)

var _ = hub.Name // the api package must not import the hub: the check reports this

// Preparation has a read and a call: handed out whole it counts as call.
type Preparation interface {
	Progress(id string) int
	Retry(id string) error
}

// Assistant answers questions (call) and says whether it is there (none).
type Assistant interface {
	Ask(q string) error
	Available() bool
}

// HealthHooks are nested hooks, classified field by field.
type HealthHooks struct {
	SessionCount func() int
}

// Store is a concrete type classified as a whole ("Store.*").
type Store struct{}

// Get reads the store.
func (*Store) Get(id string) string { return id }

// Deps are the fixture's dependencies.
type Deps struct {
	Store       *Store
	Online      func(uuid string) bool
	CallNode    func(uuid string) error
	Preparation Preparation
	Health      HealthHooks
	AI          Assistant
	ProxyV1     http.Handler
	// Unclassified has no entry in the member table.
	Unclassified func()
}

type apiHandlers struct {
	d   Deps
	mux *chi.Mux
	// hook is a closure stored when the router is built.
	hook func()
	// plain is a stored closure that reaches nothing.
	plain func()
	// transport is another package's struct whose hook the router's
	// construction sets.
	transport *http.Transport
}

// hooks is filled when the package starts.
var hooks = map[string]func(a *apiHandlers){}

func init() {
	hooks["call"] = func(a *apiHandlers) { _ = a.d.CallNode("n") }
}

// lister is a service whose constructor takes a session member.
type lister struct{ online func(string) bool }

func (a *apiHandlers) lister() *lister { return &lister{online: a.d.Online} }

func (l *lister) count() int { return 1 }

// doer is an interface of the package: a call through it is not expanded
// to every implementation.
type doer interface{ do() }

type harmless struct{}

func (harmless) do() {}

// sessionful implements doer by calling a node, but no route builds one.
type sessionful struct{ a *apiHandlers }

func (s sessionful) do() { _ = s.a.d.CallNode("n") }

func routerAt(d Deps) http.Handler {
	a := &apiHandlers{d: d}
	a.hook = func() { _ = a.d.CallNode("n") }
	a.plain = func() {}
	a.transport = &http.Transport{}
	a.transport.Proxy = func(*http.Request) (*url.URL, error) { return nil, a.d.CallNode("n") }
	local := a.viaLocal
	online := a.d.Online
	r := chi.NewRouter()
	r.Use(a.middleware)
	r.Get("/healthz", a.health)
	r.Route("/api", func(sub chi.Router) {
		sub.Get("/helper", a.viaHelper)
		sub.Get("/method-value", a.viaMethodValue)
		sub.Get("/closure", a.viaClosure)
		sub.Get("/service", a.viaService)
		sub.Get("/stored", a.viaStored)
		sub.Get("/whole", a.viaWhole)
		sub.Get("/assert", a.viaAssert)
		sub.Get("/nil", a.viaNil)
		sub.Get("/interface", a.viaInterface)
		sub.Get("/display", a.display)
		sub.Post("/session", a.session)
		sub.Post("/reenter", a.reenter)
		sub.Group(func(g chi.Router) {
			g.With(a.middleware).Get("/group", a.health)
		})
		a.extraRoutes(sub)
		sub.Get("/unclassified", a.health)
		sub.Get("/local", local)
		sub.Get("/captured", func(w http.ResponseWriter, _ *http.Request) { _ = online("n") })
		sub.Get("/map", a.viaMap)
		sub.Get("/foreign", a.viaForeign)
	})
	r.Handle("/v1/*", d.ProxyV1)
	a.mux = r
	return r
}

func (a *apiHandlers) extraRoutes(r chi.Router) {
	r.Get("/extra", a.health)
}

func (a *apiHandlers) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = a.d.Store.Get("x")
		a.plain()
		next.ServeHTTP(w, r)
	})
}

func (a *apiHandlers) health(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

// viaHelper reaches Online through a helper of the package.
func (a *apiHandlers) viaHelper(w http.ResponseWriter, _ *http.Request) {
	_ = a.isOnline("n")
}

func (a *apiHandlers) isOnline(uuid string) bool { return a.d.Online(uuid) }

// viaMethodValue hands a method value on: it reaches CallNode.
func (a *apiHandlers) viaMethodValue(w http.ResponseWriter, _ *http.Request) {
	run(a.callNode)
}

func run(f func()) { f() }

func (a *apiHandlers) callNode() { _ = a.d.CallNode("n") }

// viaClosure writes a closure that calls a node.
func (a *apiHandlers) viaClosure(w http.ResponseWriter, _ *http.Request) {
	run(func() { _ = a.d.CallNode("n") })
}

// viaService builds the lister, whose constructor takes Online.
func (a *apiHandlers) viaService(w http.ResponseWriter, _ *http.Request) {
	_ = a.lister().count()
}

// viaStored calls the closure the router's construction stored.
func (a *apiHandlers) viaStored(w http.ResponseWriter, _ *http.Request) {
	a.hook()
}

// viaWhole hands Preparation on whole.
func (a *apiHandlers) viaWhole(w http.ResponseWriter, _ *http.Request) {
	_ = progressOf(a.d.Preparation)
}

func progressOf(p Preparation) int { return p.Progress("x") }

// viaAssert asserts AI's type for a method the table does not list.
func (a *apiHandlers) viaAssert(w http.ResponseWriter, _ *http.Request) {
	if s, ok := a.d.AI.(interface{ Status() string }); ok {
		_ = s.Status()
	}
}

// viaNil only asks whether members are wired.
func (a *apiHandlers) viaNil(w http.ResponseWriter, _ *http.Request) {
	if a.d.AI == nil || a.d.CallNode == nil || a.d.Health.SessionCount == nil {
		w.WriteHeader(http.StatusNotFound)
	}
}

// viaInterface calls doer on a harmless value: sessionful's method is not
// reached.
func (a *apiHandlers) viaInterface(w http.ResponseWriter, _ *http.Request) {
	var d doer = harmless{}
	d.do()
}

// display reads session state only.
func (a *apiHandlers) display(w http.ResponseWriter, _ *http.Request) {
	_ = a.d.Online("n")
	_ = a.d.Preparation.Progress("x")
	_ = a.d.Health.SessionCount()
	_ = a.d.AI.Available()
}

// session calls a node.
func (a *apiHandlers) session(w http.ResponseWriter, _ *http.Request) {
	if err := a.d.CallNode("n"); err != nil {
		_ = errors.Unwrap(err)
	}
}

// reenter serves a request again through the router.
func (a *apiHandlers) reenter(w http.ResponseWriter, r *http.Request) {
	a.mux.ServeHTTP(w, r)
}

// viaLocal is registered through a local of the router's construction.
func (a *apiHandlers) viaLocal(w http.ResponseWriter, _ *http.Request) {
	_ = a.d.CallNode("n")
}

// viaMap calls a hook the package's init put in a map.
func (a *apiHandlers) viaMap(w http.ResponseWriter, _ *http.Request) {
	hooks["call"](a)
}

// viaForeign uses the transport whose proxy hook calls a node.
func (a *apiHandlers) viaForeign(w http.ResponseWriter, r *http.Request) {
	_, _ = a.transport.RoundTrip(r)
}

// unreferenced is registered nowhere, so its call reaches no route.
func (a *apiHandlers) unreferenced(w http.ResponseWriter, _ *http.Request) {
	_ = a.d.CallNode("n")
}

var routeSessionClasses = map[string]string{
	"GET /healthz":          "control_plane",
	"GET /api/helper":       "control_plane",
	"GET /api/method-value": "session_display",
	"GET /api/closure":      "control_plane",
	"GET /api/service":      "control_plane",
	"GET /api/stored":       "control_plane",
	"GET /api/whole":        "session_display",
	"GET /api/assert":       "session_display",
	"GET /api/nil":          "control_plane",
	"GET /api/interface":    "control_plane",
	"GET /api/display":      "session_display",
	"POST /api/session":     "session",
	"POST /api/reenter":     "control_plane",
	"GET /api/group":        "control_plane",
	"GET /api/extra":        "control_plane",
	"GET /api/gone":         "control_plane",
	"GET /api/local":        "control_plane",
	"GET /api/captured":     "control_plane",
	"GET /api/map":          "control_plane",
	"GET /api/foreign":      "control_plane",
	"CONNECT /v1/*":         "session",
	"DELETE /v1/*":          "session",
	"GET /v1/*":             "session",
	"HEAD /v1/*":            "session",
	"OPTIONS /v1/*":         "session",
	"PATCH /v1/*":           "session",
	"POST /v1/*":            "session",
	"PUT /v1/*":             "session",
	"QUERY /v1/*":           "session",
	"TRACE /v1/*":           "session",
}

var depsMemberGroups = map[string]string{
	"Store.*":              "none",
	"Online":               "read",
	"CallNode":             "call",
	"Preparation.Progress": "read",
	"Preparation.Retry":    "call",
	"Health.SessionCount":  "read",
	"AI.Ask":               "call",
	"AI.Available":         "none",
	"ProxyV1.ServeHTTP":    "call",
	"Removed":              "none",
}
