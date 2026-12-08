package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/batch"
)

// coreInventory is the method and pattern of every core route, every
// conditional mount included.
func coreInventory(t *testing.T) [][2]string {
	t.Helper()
	d := Deps{}
	withEveryCoreMount(&d)
	return inventoryRoutes(t, Router(d))
}

// A core route names an action or is on the closed list of routes that
// take none, never both: a new route without an action fails here.
func TestEveryCoreRouteNamesAnActionOrTakesNone(t *testing.T) {
	for _, route := range coreInventory(t) {
		method, pattern := route[0], route[1]
		a, named := coreRouteAction(method, pattern)
		none := routeTakesNoAction(method, pattern)
		switch {
		case named && none:
			t.Errorf("%s %s names %s and is on the list of routes without an action", method, pattern, a)
		case !named && !none:
			t.Errorf("%s %s names no action: add it to coreRouteActions (route_actions_table.go)", method, pattern)
		case named && !a.Valid():
			t.Errorf("%s %s names the zero action", method, pattern)
		}
	}
}

// Every key of the two lists is a route the router serves.
func TestRouteActionListsHaveNoStaleKeys(t *testing.T) {
	served := map[string]bool{}
	for _, route := range coreInventory(t) {
		served[route[0]+" "+route[1]] = true
		served["* "+route[1]] = true
	}
	for key := range coreRouteActions {
		if !served[key] {
			t.Errorf("coreRouteActions names %q, which no route serves", key)
		}
	}
	for key := range routesWithoutAction {
		if !served[key] {
			t.Errorf("routesWithoutAction names %q, which no route serves", key)
		}
	}
}

// The inventory prints a core route's action and nothing for a route that
// takes none.
func TestRouteInventoryPrintsCoreActions(t *testing.T) {
	d := Deps{}
	withEveryCoreMount(&d)
	lines, err := RouteInventory(Router(d))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"GET /api/v1/nodes [action=nodes.read]":                                  true,
		"PUT /api/v1/ssh-key [action=nodes.access]":                              true,
		"POST /api/v1/playground/v1/* [action=playground.use]":                   true,
		"PUT /api/v1/apikeys/{prefix}/priority [action=priority_classes.assign]": true,
		"GET /api/v1/auth/me":                                                    true,
		"GET /v1/*":                                                              true,
	}
	for _, line := range lines {
		delete(want, line)
	}
	for line := range want {
		t.Errorf("inventory has no line %q", line)
	}
}

// handlerActions are named by no route: a handler asks for them on part of
// a request (ADR 0101 decision 4). awaitingRoutes join the vocabulary ahead
// of their routes (ADR 0100, 0102, 0104, 0105); an action leaves this list
// in the change that adds its route, or the test fails.
var (
	handlerActions = []auth.Action{auth.ActionBatchesReadAll, auth.ActionAPIKeysManageAll}
	awaitingRoutes = []auth.Action{auth.ActionAuditRead, auth.ActionTenantsManage, auth.ActionLimitsRead,
		auth.ActionHeldActionsRead, auth.ActionHeldActionsCancel, auth.ActionHeldActionsCollect, auth.ActionHeldActionsDecide, auth.ActionAuditVerify}
)

// Every action is named by a route, asked for by a handler, or waiting for
// its routes; none is left over.
func TestEveryActionIsUsed(t *testing.T) {
	used := map[auth.Action]string{}
	for key, a := range coreRouteActions {
		used[a] = key
	}
	for key, a := range batch.V1RouteActions {
		used[a] = key
	}
	for _, a := range handlerActions {
		if key, ok := used[a]; ok {
			t.Errorf("%s is listed as a handler's, but %s names it", a, key)
		}
		used[a] = "a handler"
	}
	for _, a := range awaitingRoutes {
		if key, ok := used[a]; ok {
			t.Errorf("%s is listed as waiting for its routes, but %s names it", a, key)
		}
		used[a] = "its routes, later"
	}
	for _, a := range auth.AllActions() {
		if _, ok := used[a]; !ok {
			t.Errorf("%s is named by no route and asked for by no handler", a)
		}
	}
}

// A route key reads "METHOD pattern" and the pattern starts with "/".
func TestRouteActionKeysAreMethodAndPattern(t *testing.T) {
	for _, keys := range []func(func(string)){
		func(f func(string)) {
			for k := range coreRouteActions {
				f(k)
			}
		},
		func(f func(string)) {
			for k := range routesWithoutAction {
				f(k)
			}
		},
	} {
		keys(func(key string) {
			method, pattern, ok := strings.Cut(key, " ")
			if !ok || method == "" || !strings.HasPrefix(pattern, "/") || strings.Contains(pattern, " ") {
				t.Errorf("key %q is not \"METHOD pattern\"", key)
			}
		})
	}
}

// An action's level is what its routes needed before actions existed: a
// member of the default tenant is refused with ADMINISTRATOR_REQUIRED by
// exactly the routes of an administrator's action.
func TestActionLevelIsWhetherTheRouteNeededAnAdministrator(t *testing.T) {
	answers := readRouteAnswers(t)
	rig := newTokenRig(t, withEveryCoreMount)
	t.Cleanup(func() { _ = rig.st.Close() })
	for _, route := range inventoryRoutes(t, rig.h) {
		key := route[0] + " " + route[1]
		a, ok := coreRouteAction(route[0], route[1])
		if !ok {
			continue
		}
		answer, ok := answers[key]
		if !ok {
			t.Errorf("%s is not in %s", key, routeAnswersGolden)
			continue
		}
		admin := answer[0] == fmt.Sprintf("%d %s", http.StatusForbidden, ErrorAdministratorRequired)
		needed := answer[1] == fmt.Sprintf("%d %s", http.StatusForbidden, ErrorAdministratorRequired)
		if admin {
			t.Errorf("%s refuses an administrator: %s", key, answer[0])
		}
		if (a.Level() == auth.LevelAdmin) != needed {
			t.Errorf("%s names %s, a %v's action, but a member's answer is %s", key, a, a.Level(), answer[1])
		}
	}
}
