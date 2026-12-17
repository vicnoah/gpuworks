package api

import (
	"net/http"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/aihelper"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/batch"
)

var effectRank = map[aihelper.Effect]int{effectRead: 0, effectRecoverable: 1, effectIrreversible: 2}

// Every action of the vocabulary declares its effect, one of the three, and
// no row names something that is not an action: a new action is offered to
// a narrow token only once someone has said what it does.
func TestEveryActionHasADeclaredEffect(t *testing.T) {
	for _, a := range auth.AllActions() {
		row, ok := actionEffectTable[a]
		if !ok {
			t.Errorf("%s declares no effect in actionEffectTable", a)
			continue
		}
		if _, known := effectRank[row.effect]; !known {
			t.Errorf("%s declares effect %q", a, row.effect)
		}
	}
	for a := range actionEffectTable {
		if !a.Valid() {
			t.Errorf("actionEffectTable has a row for %d, not an action", a)
		}
	}
	if len(actionEffectTable) != len(auth.AllActions()) {
		t.Errorf("actionEffectTable has %d rows for %d actions", len(actionEffectTable), len(auth.AllActions()))
	}
}

// routesEffectOfActions is, for each action a core route names, the most
// its routes do as a request is judged (routeEffect): a route of any
// method ("*") counts for a GET and for every method routeEffects lists for
// its pattern, and a GET that hands out a credential (credentialReads)
// counts as it is listed.
func routesEffectOfActions(t *testing.T) map[auth.Action]aihelper.Effect {
	t.Helper()
	out := map[auth.Action]aihelper.Effect{}
	for key, act := range coreRouteActions {
		method, pattern, _ := strings.Cut(key, " ")
		methods := []string{method}
		if method == "*" {
			methods = []string{http.MethodGet}
			for listed := range routeEffects {
				m, p, _ := strings.Cut(listed, " ")
				if p == pattern {
					methods = append(methods, m)
				}
			}
			if len(methods) == 1 {
				t.Errorf("%s takes any method, but routeEffects lists none for it: its writes would count as reads", key)
			}
		}
		for _, m := range methods {
			e := routeEffect(m, pattern, nil)
			if cur, ok := out[act]; !ok || effectRank[e] > effectRank[cur] {
				out[act] = e
			}
		}
	}
	return out
}

// A declared effect is never below what the action's core routes do. It
// equals it with no reason given, or is above it - or the action has no
// core route - with the reason its routes do not show it. An action whose
// /v1 routes write is not a read.
func TestDeclaredActionEffectsAreNotBelowTheirRoutes(t *testing.T) {
	byRoutes := routesEffectOfActions(t)
	for _, a := range auth.AllActions() {
		row, ok := actionEffectTable[a]
		if !ok {
			continue // TestEveryActionHasADeclaredEffect
		}
		routes, named := byRoutes[a]
		switch {
		case !named && row.why == "":
			t.Errorf("%s: no core route names it, so its row says why it is %s", a, row.effect)
		case named && effectRank[row.effect] < effectRank[routes]:
			t.Errorf("%s declares %s, below its routes' %s", a, row.effect, routes)
		case named && row.effect == routes && row.why != "":
			t.Errorf("%s declares what its routes do (%s): drop the reason %q", a, routes, row.why)
		case named && row.effect != routes && row.why == "":
			t.Errorf("%s declares %s above its routes' %s without saying why", a, row.effect, routes)
		}
	}
	for key, a := range batch.V1RouteActions {
		if method, _, _ := strings.Cut(key, " "); method != http.MethodGet && actionEffect(a) == effectRead {
			t.Errorf("%s writes (%s), but %s is declared a read", key, method, a)
		}
	}
}

// The actions whose routes do not show what they do, and that a read or a
// recoverable token is therefore not offered: named here by hand, apart
// from the table, so that a row lowered back to a read fails.
func TestActionsBeyondTheirRoutesAreIrreversible(t *testing.T) {
	for _, a := range []auth.Action{
		auth.ActionPlaygroundUse, auth.ActionNodesTerminal, auth.ActionBatchesSubmit, auth.ActionAPIKeysManageAll,
		auth.ActionTenantsManage, auth.ActionHeldActionsDecide, auth.ActionHeldActionsCollect, auth.ActionHeldActionsCancel,
	} {
		if e := actionEffect(a); e != effectIrreversible {
			t.Errorf("%s = %s, want irreversible", a, e)
		}
	}
	for _, a := range []auth.Action{auth.ActionBatchesReadAll, auth.ActionAuditRead, auth.ActionAuditVerify, auth.ActionHeldActionsRead} {
		if e := actionEffect(a); e != effectRead {
			t.Errorf("%s = %s, want read", a, e)
		}
	}
	if e := actionEffect(auth.NoAction); e != effectIrreversible {
		t.Errorf("an action with no row = %s, want irreversible", e)
	}
}
