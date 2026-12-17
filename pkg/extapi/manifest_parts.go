package extapi

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	verbPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}(\.[a-z][a-z0-9_]{0,31}){0,2}$`)
	// A locale key: "x.<id>.nav.backups".
	localeKeyPattern = regexp.MustCompile(`^[a-z][A-Za-z0-9_]{0,63}(\.[A-Za-z0-9_]{1,64}){0,7}$`)
	devicePattern    = regexp.MustCompile(`^/dev/[A-Za-z0-9_][A-Za-z0-9_./-]{0,126}$`)
)

// Members that are the signature and trust material themselves, never listed.
var unlistedMembers = []string{"manifest.json", "manifest.sig", "publisher.crt"}

func (m *Manifest) validateRoutes() *fieldError {
	seen := map[string]bool{}
	access := []string{RouteAdmin, RouteAdminSession, RouteMember, RoutePublic}
	if m.Schema >= ManifestSchema2 {
		access = append(access, RouteRole)
	}
	for i, r := range m.Routes {
		at := joinPath("routes", strconv.Itoa(i))
		if f := m.checkRouteScope(at, r); f != nil {
			return f
		}
		if f := first(
			oneOf(joinPath(at, "method"), r.Method, "GET", "POST", "PUT", "PATCH", "DELETE"),
			matches(joinPath(at, "pattern"), r.Pattern, routePatternPattern),
			matches(joinPath(at, "action"), r.Action, verbPattern),
			oneOf(joinPath(at, "access"), r.Access, access...),
			optionalMatches(joinPath(at, "feature"), r.Feature, featureKeyPattern),
			inRange(joinPath(at, "max_body"), r.MaxBody, 0, MaxRouteMaxBody),
			inRange(joinPath(at, "timeout_s"), int64(r.TimeoutS), 0, MaxRouteTimeoutS),
		); f != nil {
			return f
		}
		if f := checkRouteSegments(joinPath(at, "pattern"), r.Pattern); f != nil {
			return f
		}
		verb, ok := strings.CutPrefix(r.Action, m.ID+".")
		if !ok || verb == "" {
			return &fieldError{field: joinPath(at, "action"), rule: RuleRelation}
		}
		if (r.Feature == "") == !r.Ungated {
			return &fieldError{field: joinPath(at, "feature"), rule: RuleExclusive}
		}
		if r.Feature != "" && !m.declares(r.Feature) {
			return &fieldError{field: joinPath(at, "feature"), rule: RuleRelation}
		}
		if r.WriteWhenReadOnly && (r.Method == "GET" || r.Feature == "") {
			return &fieldError{field: joinPath(at, "write_when_read_only"), rule: RuleRelation}
		}
		if r.AIReadable && r.Method != "GET" {
			return &fieldError{field: joinPath(at, "ai_readable"), rule: RuleRelation}
		}
		if r.WebSocket && (r.Method != "GET" || r.Stream) {
			return &fieldError{field: joinPath(at, "websocket"), rule: RuleRelation}
		}
		// A role route will answer members a role is granted to (ADR
		// 0081), so it may not serve HTML any more than a member's route.
		if r.HTML && (r.Access == RouteMember || r.Access == RouteRole) {
			return &fieldError{field: joinPath(at, "html"), rule: RuleRelation}
		}
		if r.Cookies && r.Access != RoutePublic {
			return &fieldError{field: joinPath(at, "cookies"), rule: RuleRelation}
		}
		if r.MaxBody > DefaultRouteMaxBody && !slices.Contains(m.Permissions, "http:uploads") {
			return &fieldError{field: joinPath(at, "max_body"), rule: RuleRelation}
		}
		if r.Rate != nil {
			if r.Access != RoutePublic {
				return &fieldError{field: joinPath(at, "rate"), rule: RuleRelation}
			}
			if f := first(
				inRange(joinPath(at, "rate.per_minute"), int64(r.Rate.PerMinute), 1, 100000),
				inRange(joinPath(at, "rate.burst"), int64(r.Rate.Burst), 1, 100000),
			); f != nil {
				return f
			}
		}
		key := r.Method + " " + routeShape(r.Pattern)
		if seen[key] {
			return &fieldError{field: joinPath(at, "pattern"), rule: RuleDuplicate}
		}
		seen[key] = true
	}
	return nil
}

func (m *Manifest) validateParts() *fieldError {
	if u := m.UI; u != nil {
		if f := first(
			oneOf("ui.mode", u.Mode, UIModeModule, UIModeIframe),
			memberUnder("ui.entry", u.Entry, "ui/"),
			m.listed("ui.entry", u.Entry),
			u.SDK.validate("ui.sdk"),
		); f != nil {
			return f
		}
		ids := map[string]bool{}
		for i, n := range u.Nav {
			at := joinPath("ui.nav", strconv.Itoa(i))
			if f := first(
				matches(joinPath(at, "id"), n.ID, wordPattern),
				matches(joinPath(at, "group"), n.Group, wordPattern),
				matches(joinPath(at, "label_key"), n.LabelKey, localeKeyPattern),
				matches(joinPath(at, "path"), n.Path, consolePathPattern),
				optionalMatches(joinPath(at, "feature"), n.Feature, featureKeyPattern),
			); f != nil {
				return f
			}
			if ids[n.ID] {
				return &fieldError{field: joinPath(at, "id"), rule: RuleDuplicate}
			}
			ids[n.ID] = true
			if n.Feature != "" && !m.declares(n.Feature) {
				return &fieldError{field: joinPath(at, "feature"), rule: RuleRelation}
			}
		}
	}
	if n := m.Node; n != nil {
		if f := first(memberUnder("node.app", n.App, "node/"), m.listed("node.app", n.App)); f != nil {
			return f
		}
		for i, img := range n.Images {
			at := joinPath("node.images", strconv.Itoa(i))
			if f := first(memberUnder(at, img, "node/images/"), m.listed(at, img)); f != nil {
				return f
			}
		}
	}
	if r := m.Runtime; r != nil {
		if f := first(
			oneOf("runtime.lifecycle", r.Lifecycle, LifecycleResident, LifecycleOnDemand),
			inRange("runtime.mem_mib", int64(r.MemMiB), 0, 1<<20),
			inRange("runtime.cpu_milli", int64(r.CPUMilli), 0, 1<<20),
			inRange("runtime.max_concurrency", int64(r.MaxConcurrency), 0, 1024),
			checkSortedSet("runtime.devices", r.Devices, devicePattern),
		); f != nil {
			return f
		}
	}
	if s := m.Storage; s != nil {
		if f := first(
			oneOf("storage.kind", s.Kind, StorageSQLite, StorageFiles),
			oneOf("storage.ha", s.HA, StorageHAShipped, StorageLeaderLocal),
			inRange("storage.state_version", int64(s.StateVersion), 1, maxSafeInteger),
		); f != nil {
			return f
		}
	}
	for i, h := range m.HostSetup {
		at := joinPath("host_setup", strconv.Itoa(i))
		if f := first(
			oneOf(joinPath(at, "type"), h.Type, HostSetupUSBDevice),
			matches(joinPath(at, "vendor_id"), h.VendorID, usbIDPattern),
			matches(joinPath(at, "product_id"), h.ProductID, usbIDPattern),
		); f != nil {
			return f
		}
		for _, prev := range m.HostSetup[:i] {
			if prev == h {
				return &fieldError{field: at, rule: RuleDuplicate}
			}
		}
	}
	return nil
}

// laterSchemaFields refuses, in a schema 1 manifest, a field schema 1 does
// not define (a route's scope) as a schema 1 reader refuses it: an unknown
// field, the first in key order. Manifest.Validate reports it as
// ErrorWireUnknownField.
func (m *Manifest) laterSchemaFields() *fieldError {
	if m.Schema >= ManifestSchema2 {
		return nil
	}
	for i, r := range m.Routes {
		if r.Scope != "" {
			return &fieldError{field: joinPath(joinPath("routes", strconv.Itoa(i)), "scope")}
		}
	}
	return nil
}

// checkRouteScope checks route r's scope at path at, at schema 2: tenant or
// platform, or none; a public route, which has no caller, has none.
func (m *Manifest) checkRouteScope(at string, r RouteDecl) *fieldError {
	field := joinPath(at, "scope")
	switch {
	case r.Scope == "":
		return nil
	case r.Access == RoutePublic:
		return &fieldError{field: field, rule: RuleRelation}
	}
	return oneOf(field, r.Scope, RouteScopeTenant, RouteScopePlatform)
}

// validateRequiredParts makes every part name the capability it needs, so a
// server without it refuses the package by capability.
func (m *Manifest) validateRequiredParts() *fieldError {
	needs := []struct {
		has bool
		cap string
	}{
		{len(m.Routes) > 0, CapRoutes},
		{m.UI != nil, CapUIBundle},
		{m.Node != nil, CapNodeApp},
		{len(m.HostSetup) > 0, CapHostSetup},
		{len(m.Settings) > 0, CapHostConfig},
	}
	for _, n := range needs {
		if n.has && m.Requires[n.cap] == 0 {
			return &fieldError{field: joinPath("requires", n.cap), rule: RuleRequired}
		}
	}
	for name := range m.Uses {
		if m.Requires[name] != 0 {
			return &fieldError{field: joinPath("uses", name), rule: RuleExclusive}
		}
	}
	// A WebSocket route needs its own capability: a server that serves
	// routes but not upgrades must not accept the package as if it did.
	for i, r := range m.Routes {
		if r.WebSocket && m.Requires[CapRoutesWebSocket] == 0 && m.Uses[CapRoutesWebSocket] == 0 {
			return &fieldError{field: joinPath(joinPath("routes", strconv.Itoa(i)), "websocket"), rule: RuleRelation}
		}
	}
	return nil
}

// checkRouteSegments refuses what the route grammar lets through but a
// router could match differently: an empty, "." or ".." segment, and a
// parameter named twice.
func checkRouteSegments(path, pattern string) *fieldError {
	if pattern == "/" {
		return nil
	}
	var params []string
	for seg := range strings.SplitSeq(pattern[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return &fieldError{field: path, rule: RuleGrammar}
		}
		if name, ok := strings.CutPrefix(seg, "{"); ok {
			if slices.Contains(params, name) {
				return &fieldError{field: path, rule: RuleDuplicate}
			}
			params = append(params, name)
		}
	}
	return nil
}

// routeShape is the pattern with every parameter name dropped: two routes
// of one method whose shapes are equal match exactly the same paths, so
// the server's router and the plugin's own could pick different ones.
func routeShape(pattern string) string {
	segs := strings.Split(pattern, "/")
	for i, seg := range segs {
		if strings.HasPrefix(seg, "{") {
			segs[i] = "{}"
		}
	}
	return strings.Join(segs, "/")
}

// listed reports a member a part names but Files does not list.
func (m *Manifest) listed(path, member string) *fieldError {
	for _, f := range m.Files {
		if f.Path == member {
			return nil
		}
	}
	return &fieldError{field: path, rule: RuleRelation}
}

func memberUnder(path, member, dir string) *fieldError {
	if f := matches(path, member, filePathPattern); f != nil {
		return f
	}
	if !strings.HasPrefix(member, dir) {
		return &fieldError{field: path, rule: RuleRelation}
	}
	return nil
}

func validateFiles(files []FileEntry) *fieldError {
	if len(files) == 0 {
		return &fieldError{field: "files", rule: RuleRequired}
	}
	for i, f := range files {
		at := joinPath("files", strconv.Itoa(i))
		if p := first(
			matches(joinPath(at, "path"), f.Path, filePathPattern),
			inRange(joinPath(at, "size"), f.Size, 0, maxSafeInteger),
			matches(joinPath(at, "sha256"), f.SHA256, sha256HexPattern),
		); p != nil {
			return p
		}
		if slices.Contains(unlistedMembers, f.Path) || hasDotSegment(f.Path) {
			return &fieldError{field: joinPath(at, "path"), rule: RuleGrammar}
		}
		if i > 0 && files[i-1].Path == f.Path {
			return &fieldError{field: joinPath(at, "path"), rule: RuleDuplicate}
		}
		if i > 0 && files[i-1].Path > f.Path {
			return &fieldError{field: joinPath(at, "path"), rule: RuleOrder}
		}
	}
	return nil
}

func hasDotSegment(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}
