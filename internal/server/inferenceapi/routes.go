package inferenceapi

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/serverconfig"
)

// A custom route is an HTTP interface of a callable engine that is none of
// the registered operations: a path the template declares, the engine path
// it goes to, and the methods it takes (ADR 0139). The gateway routes such a
// request, authenticates, balances and records it, but treats its body and
// reply as opaque: it neither reads nor changes them.
//
// A route's path is how clients name it. Under a deployment's own address
// (ServePrefix) every route is reachable; under the shared /v1 address only
// routes whose path is under /v1/, and then the request names its model as
// any /v1 request does.
type Route struct {
	// Name identifies the route within its spec: lower_snake. Request
	// records and examples name the route by it.
	Name string `yaml:"name" json:"name"`
	// Path is the client-facing path. A trailing "/*" makes it a prefix
	// route: the rest of the request path is appended to Upstream's prefix.
	Path string `yaml:"path" json:"path"`
	// Upstream is the engine path; empty means the same as Path.
	Upstream string `yaml:"upstream,omitempty" json:"upstream,omitempty"`
	// Methods are the HTTP methods the route takes; empty means POST.
	Methods []string `yaml:"methods,omitempty" json:"methods,omitempty"`
}

// ServePrefix starts a deployment's own address: /serve/<served name>/<path>.
// The served name is one path segment, percent-encoded when it holds "/".
const ServePrefix = serverconfig.ServePrefix

// HealthProbe values. The empty value is the default HTTP probe, which wants
// 200 from the health endpoint; HealthProbeResponds takes any answer below
// 500 as ready, for a service without a health endpoint of its own.
const (
	HealthProbeHTTP     = ""
	HealthProbeResponds = "responds"
)

const maxRoutes = 64

var (
	routeNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	// routePathPattern is the characters a route path may hold: those a URL
	// path carries unescaped, so a request path matches it the same way
	// decoded or escaped, but for "$" and "!", which a shell reads inside
	// the double quotes the examples put a URL in.
	routePathPattern = regexp.MustCompile(`^/[A-Za-z0-9._~&'()+,;=:@/*-]*$`)
	routeMethods     = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions}
)

// IsPrefix reports whether the route is a prefix route ("/files/*").
func (r Route) IsPrefix() bool { return strings.HasSuffix(r.Path, "/*") }

// Allows reports whether the route takes method.
func (r Route) Allows(method string) bool {
	for _, m := range r.Methods {
		if m == method {
			return true
		}
	}
	return false
}

// NormalizeRoutes validates a copy of routes, as a contract's are
// (NormalizeContract), and returns it.
func NormalizeRoutes(routes []Route) ([]Route, error) {
	out := append([]Route(nil), routes...)
	for index := range out {
		out[index].Methods = append([]string(nil), out[index].Methods...)
	}
	if err := normalizeRoutes(out); err != nil {
		return nil, err
	}
	return out, nil
}

// normalizeRoutes validates routes in place: names, paths and methods, and
// that no two routes and no route and registered path claim the same path.
func normalizeRoutes(routes []Route) error {
	if len(routes) > maxRoutes {
		return fmt.Errorf("API declares %d routes; at most %d are allowed", len(routes), maxRoutes)
	}
	names, paths := map[string]bool{}, map[string]bool{}
	for index := range routes {
		route := &routes[index]
		route.Name = strings.TrimSpace(route.Name)
		route.Path = strings.TrimSpace(route.Path)
		route.Upstream = strings.TrimSpace(route.Upstream)
		if !routeNamePattern.MatchString(route.Name) {
			return fmt.Errorf("API route %d: name %q must be lower_snake (a-z, 0-9, _), starting with a letter", index, route.Name)
		}
		if names[route.Name] {
			return fmt.Errorf("duplicate API route name %q", route.Name)
		}
		names[route.Name] = true
		if err := validRoutePath(route.Path); err != nil {
			return fmt.Errorf("API route %s path: %w", route.Name, err)
		}
		if route.Upstream == "" {
			route.Upstream = route.Path
		}
		if err := validRoutePath(route.Upstream); err != nil {
			return fmt.Errorf("API route %s upstream: %w", route.Name, err)
		}
		if route.IsPrefix() != strings.HasSuffix(route.Upstream, "/*") {
			return fmt.Errorf("API route %s: path and upstream must both end in /* or neither", route.Name)
		}
		if paths[route.Path] {
			return fmt.Errorf("API route %s: path %q is declared twice", route.Name, route.Path)
		}
		paths[route.Path] = true
		if IsStandardPath(strings.TrimSuffix(route.Path, "*")) {
			return fmt.Errorf("API route %s: path %q is a platform inference path; declare it as an operation", route.Name, route.Path)
		}
		methods, err := normalizeMethods(route.Methods)
		if err != nil {
			return fmt.Errorf("API route %s: %w", route.Name, err)
		}
		route.Methods = methods
	}
	return nil
}

func validRoutePath(value string) error {
	if !routePathPattern.MatchString(value) || strings.Contains(value, "//") || strings.Contains(value, "/../") ||
		strings.Contains(value, "/./") || strings.HasSuffix(value, "/..") || strings.HasSuffix(value, "/.") {
		return fmt.Errorf("%q must be an absolute path of unescaped URL path characters, without empty, . or .. segments", value)
	}
	if strings.Contains(strings.TrimSuffix(value, "/*"), "*") {
		return fmt.Errorf("%q: * may only end a prefix path as /*", value)
	}
	return nil
}

func normalizeMethods(methods []string) ([]string, error) {
	if len(methods) == 0 {
		return []string{http.MethodPost}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(methods))
	for _, method := range methods {
		method = strings.ToUpper(strings.TrimSpace(method))
		if !contains(routeMethods, method) {
			return nil, fmt.Errorf("method %q is not one of %s", method, strings.Join(routeMethods, ", "))
		}
		if !seen[method] {
			seen[method] = true
			out = append(out, method)
		}
	}
	return out, nil
}

// standardPaths are the /v1 paths the gateway itself gives a meaning to:
// every registered operation endpoint and discovery route, the auxiliary
// routes, and the agent protocols whose usage it reads. A custom route never
// claims one of them, so a request on it keeps the platform's handling.
var standardPaths = func() map[string]bool {
	paths := map[string]bool{"/v1/models": true, "/v1/audio/voices": true, "/v1/files": true, "/v1/batches": true, "/v1/key": true}
	for _, definition := range definitions {
		for _, endpoint := range definition.AllowedEndpoints {
			paths[endpoint] = true
		}
	}
	for _, route := range auxiliaryRoutes {
		paths[route.Path] = true
	}
	for endpoint := range protocolUsages {
		paths[endpoint] = true
	}
	return paths
}()

// IsStandardPath reports whether path is one the gateway gives a meaning to
// (standardPaths), or lies under the asynchronous lifecycle or batch routes
// of one.
func IsStandardPath(path string) bool {
	if standardPaths[path] {
		return true
	}
	for _, root := range []string{"/v1/videos/", "/v1/files/", "/v1/batches/"} {
		if strings.HasPrefix(path, root) {
			return true
		}
	}
	return false
}

// RouteTable is a contract's routes compiled for matching: exact paths by
// map, prefix routes longest first. The zero value matches nothing.
type RouteTable struct {
	exact    map[string]Route
	prefixes []Route
}

// CompileRoutes builds the table of normalized routes.
func CompileRoutes(routes []Route) RouteTable {
	if len(routes) == 0 {
		return RouteTable{}
	}
	table := RouteTable{exact: make(map[string]Route, len(routes))}
	for _, route := range routes {
		if route.IsPrefix() {
			table.prefixes = append(table.prefixes, route)
		} else {
			table.exact[route.Path] = route
		}
	}
	sort.SliceStable(table.prefixes, func(i, j int) bool { return len(table.prefixes[i].Path) > len(table.prefixes[j].Path) })
	return table
}

// Empty reports whether the table has no route.
func (t RouteTable) Empty() bool { return len(t.exact) == 0 && len(t.prefixes) == 0 }

// RouteMatch is a request path matched to a route: the engine path it goes
// to, decoded, and escaped when the request's own escaping could be kept
// (empty otherwise; the decoded path is then sent as Go escapes it).
type RouteMatch struct {
	Route       Route
	Upstream    string
	UpstreamRaw string
}

// Match finds the route of a request path: an exact route first, else the
// longest prefix route. path is the decoded request path, escaped its
// escaped form (url.URL.EscapedPath). A standard path never matches.
func (t RouteTable) Match(path, escaped string) (RouteMatch, bool) {
	if t.Empty() || IsStandardPath(path) {
		return RouteMatch{}, false
	}
	if route, ok := t.exact[path]; ok {
		return RouteMatch{Route: route, Upstream: route.Upstream}, true
	}
	for _, route := range t.prefixes {
		base := strings.TrimSuffix(route.Path, "*")
		if !strings.HasPrefix(path, base) {
			continue
		}
		// A dot segment would leave the declared prefix once the engine
		// cleans the path: such a path is not the route's.
		if hasDotSegment(strings.TrimPrefix(path, base)) {
			continue
		}
		upstreamBase := strings.TrimSuffix(route.Upstream, "*")
		match := RouteMatch{Route: route, Upstream: upstreamBase + strings.TrimPrefix(path, base)}
		// The declared prefix holds no character that escapes, so an
		// escaped path that starts with it carries the same rest escaped.
		if escaped != path && strings.HasPrefix(escaped, base) {
			match.UpstreamRaw = upstreamBase + strings.TrimPrefix(escaped, base)
		}
		return match, true
	}
	return RouteMatch{}, false
}

// hasDotSegment reports whether a path rest holds a "." or ".." segment.
func hasDotSegment(rest string) bool {
	for _, segment := range strings.Split(rest, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

// SplitServePath splits a deployment address path, /serve/<name>/<rest>,
// into the served name (unescaped) and the rest, decoded and escaped. ok is
// false for a path outside ServePrefix or without a name; rest is "" when
// the path ends at the name.
func SplitServePath(escapedPath string) (name, rest, restEscaped string, ok bool) {
	if !strings.HasPrefix(escapedPath, ServePrefix) {
		return "", "", "", false
	}
	tail := strings.TrimPrefix(escapedPath, ServePrefix)
	segment, after, _ := strings.Cut(tail, "/")
	name, err := url.PathUnescape(segment)
	if err != nil || strings.TrimSpace(name) == "" {
		return "", "", "", false
	}
	if after == "" && !strings.HasSuffix(tail, "/") {
		return name, "", "", true
	}
	restEscaped = "/" + after
	rest, err = url.PathUnescape(restEscaped)
	if err != nil {
		return "", "", "", false
	}
	return name, rest, restEscaped, true
}

// ServePath is the deployment address of path for served name: the name
// is one escaped segment, with "$" escaped too so the address can stand in
// a shell's double quotes.
func ServePath(name, path string) string {
	return ServePrefix + strings.ReplaceAll(url.PathEscape(name), "$", "%24") + path
}
