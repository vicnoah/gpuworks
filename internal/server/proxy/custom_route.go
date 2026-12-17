package proxy

import (
	"context"
	"net/http"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/inferenceapi"
)

// A deployment has two addresses on the gateway (ADR 0139): the shared /v1
// one, where the request names its model, and its own,
// /serve/<served name>/<path>, where the path does. Under its own address a
// request reaches the routes its template declares and the /v1 paths any
// deployment serves; under /v1 only /v1 paths. A request on a declared route
// is opaque: the gateway routes, authenticates, balances and records it, but
// neither reads nor changes its body or its reply, and sends it to the
// route's engine path.

// serveAddressKey marks a request that came on a deployment's own address;
// its value is the served name the path named.
type serveAddressKey struct{}

// openServeAddress turns a request on a deployment's own address into one
// on the rest of its path, remembering the served name, on a URL of its own
// (the caller's request keeps its path, for the access log). It answers
// before any deployment is chosen or woken, and handled is true, when the
// path names no deployment or nothing after it (ROUTE_NOT_FOUND), or a path
// outside /v1 that no deployment of the name exposes (exposedOnAddress).
// Otherwise the body is made replayable here, as extractModel does on /v1:
// the affinity key and the preemption replay read it before a target is
// served. cleanup releases that body.
func (p *Proxy) openServeAddress(w http.ResponseWriter, r *http.Request) (_ *http.Request, name string, cleanup func(), handled bool) {
	cleanup = func() {}
	name, rest, restEscaped, ok := inferenceapi.SplitServePath(r.URL.EscapedPath())
	if !ok || rest == "" {
		writeAPIError(w, r, ErrorRouteNotFound, map[string]any{"path": r.URL.Path})
		return r, "", cleanup, true
	}
	u := *r.URL
	u.Path, u.RawPath = rest, ""
	if restEscaped != rest {
		u.RawPath = restEscaped
	}
	r = r.WithContext(context.WithValue(r.Context(), serveAddressKey{}, name))
	r.URL = &u
	if rejection := p.exposedOnAddress(w, r, name); rejection != nil {
		writeRefusal(w, r, rejection)
		return r, "", cleanup, true
	}
	cleanup, err := ensureReplayableBody(r, p.maxBodyBytes)
	if err != nil {
		writeRefusal(w, r, requestRefusal(err))
		return r, "", cleanup, true
	}
	return r, name, cleanup, false
}

// exposedOnAddress refuses a request on a deployment's own address whose
// path no deployment of the name in the route snapshot exposes, before one is
// chosen, leased or woken: MODEL_ROUTE_NOT_EXPOSED for a path no route
// matches, METHOD_NOT_ALLOWED (with Allow) when the routes that match take
// another method.
// /v1 paths, and a name the snapshot does not have (the selection answers
// for it), go on; serveCustomRoute decides again for the deployment chosen.
func (p *Proxy) exposedOnAddress(w http.ResponseWriter, r *http.Request, name string) *refusal {
	if strings.HasPrefix(r.URL.Path, "/v1/") || p.routes == nil {
		return nil
	}
	snap := p.routes.current.Load()
	if snap == nil {
		return nil
	}
	deployments, ok := snap.byName[routeKey{tenant: requestTenant(r.Context()), name: name}]
	if !ok {
		return nil
	}
	var methods []string
	for _, rd := range deployments {
		match, matched := rd.routes.Match(r.URL.Path, r.URL.EscapedPath())
		if !matched {
			continue
		}
		if match.Route.Allows(r.Method) {
			return nil
		}
		if methods == nil {
			methods = match.Route.Methods
		}
	}
	if methods == nil {
		return refuse(ErrorModelRouteNotExposed, map[string]any{"model": name, "method": r.Method, "path": r.URL.Path})
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	return refuse(ErrorMethodNotAllowed, map[string]any{"path": r.URL.Path, "method": strings.Join(methods, ", ")})
}

// servedByAddress reports whether r came on a deployment's own address.
func servedByAddress(r *http.Request) bool {
	_, ok := r.Context().Value(serveAddressKey{}).(string)
	return ok
}

// serveCustomRoute serves a request whose deployment and target are chosen
// (routes are the deployment's, routeTable.routesOf) when its path is one
// of the deployment's routes, or refuses it when it
// came on the deployment's own address on a path the deployment does not
// expose. handled is false for a request that goes on as any /v1 request.
func (p *Proxy) serveCustomRoute(w http.ResponseWriter, r *http.Request, modelName string, deploymentID uint, routes inferenceapi.RouteTable, tgt target) bool {
	match, matched := routes.Match(r.URL.Path, r.URL.EscapedPath())
	deny := func(rejection *refusal) {
		p.releaseTarget(tgt)
		p.acctFor(r.Context()).RecordImmediate(deploymentID, rejection.status(), false)
		writeRefusal(w, r, rejection)
	}
	if !matched {
		if servedByAddress(r) && !strings.HasPrefix(r.URL.Path, "/v1/") {
			deny(refuse(ErrorModelRouteNotExposed, map[string]any{"model": modelName, "method": r.Method, "path": r.URL.Path}))
			return true
		}
		return false
	}
	if !match.Route.Allows(r.Method) {
		w.Header().Set("Allow", strings.Join(match.Route.Methods, ", "))
		deny(refuse(ErrorMethodNotAllowed, map[string]any{"path": r.URL.Path, "method": strings.Join(match.Route.Methods, ", ")}))
		return true
	}
	tgt.upstreamPath, tgt.upstreamRawPath, tgt.opaque = match.Upstream, match.UpstreamRaw, true
	p.serveOpaque(w, r, modelName, tgt, deploymentID)
	return true
}

// serveOpaque sends a request on a declared route to its target as the
// client sent it: no model rename (the target's public name stays empty, so
// a retry renames nothing either), no gateway-owned fields, no usage
// request, no chat input check and no preemption replay. Its body is made
// replayable first, so a retry can send it again.
func (p *Proxy) serveOpaque(w http.ResponseWriter, r *http.Request, modelName string, tgt target, deploymentID uint) {
	r, _ = p.identify(r, modelName)
	cleanup, err := ensureReplayableBody(r, p.maxBodyBytes)
	defer cleanup()
	if err != nil {
		p.releaseTarget(tgt)
		rejection := requestRefusal(err)
		p.acctFor(r.Context()).RecordImmediate(deploymentID, rejection.status(), false)
		writeRefusal(w, r, rejection)
		return
	}
	p.serveTarget(w, r, tgt, deploymentID)
}

// opaqueRequest reports whether the request in ctx goes to a declared route
// (serveOpaque), whose reply the gateway passes on unread.
func opaqueRequest(ctx context.Context) bool {
	tgt, _ := ctx.Value(targetKey).(target)
	return tgt.opaque
}
