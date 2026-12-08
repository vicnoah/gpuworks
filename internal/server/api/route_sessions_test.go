package api

import (
	"slices"
	"strings"
	"testing"
)

// Every route of the inventory has its class toward agent sessions, and
// the table names no route the inventory lacks (ADR 0126 decision 3).
// Whether each route keeps to its class is scripts/sessionreach's, run by
// make check-architecture.
func TestEveryRouteHasASessionClass(t *testing.T) {
	inventory := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(fullRouteInventory), "\n") {
		key, _, _ := strings.Cut(line, " [")
		inventory[key] = true
		if _, ok := routeSessionClasses[key]; !ok {
			t.Errorf("route %s has no session class: add it to routeSessionClasses (control_plane, session_display or session)", key)
		}
	}
	for key, class := range routeSessionClasses {
		if !inventory[key] {
			t.Errorf("routeSessionClasses classifies %s, which is no route of fullRouteInventory", key)
		}
		if !slices.Contains([]sessionClass{routeControlPlane, routeSessionDisplay, routeSession}, class) {
			t.Errorf("%s has class %q", key, class)
		}
	}
}
