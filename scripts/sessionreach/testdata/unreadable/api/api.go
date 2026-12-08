// Package api registers routes in ways the check cannot read: a pattern
// that is not a constant, a router handed to a function value, and a
// router call it does not know. Each is an error, never a skipped route.
package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// Deps are empty: the fixture is about the registrations.
type Deps struct{}

type apiHandlers struct {
	d   Deps
	mux *chi.Mux
}

func pattern() string { return "/dynamic" }

var register = func(r chi.Router) { r.Get("/hidden", nil) }

func routerAt(d Deps) http.Handler {
	a := &apiHandlers{d: d}
	r := chi.NewRouter()
	r.Get(pattern(), a.health)
	register(r)
	r.Mount("/sub", http.NotFoundHandler())
	r.Get("/known", a.health)
	r.Get("/known", a.health)
	switch {
	case d == Deps{}:
		r.Get("/in-switch", a.health)
	}
	go func() { r.Get("/in-goroutine", a.health) }()
	a.mux = r
	return r
}

func (a *apiHandlers) health(w http.ResponseWriter, _ *http.Request) {}

var routeSessionClasses = map[string]string{"GET /known": "control_plane", "GET /in-switch": "control_plane"}

var depsMemberGroups = map[string]string{}
