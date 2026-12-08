package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

type violation struct {
	route, class string
	reach        reach
}

type report struct {
	errs                         []string
	hubChain                     []string
	inventory                    []string
	sourceOnly, inventoryOnly    []string
	unclassifiedRoutes           []string
	staleRoutes                  []string
	missingMembers, staleMembers []string
	violations                   []violation
	proxy                        proxyResult
	classOf                      map[string]string
	classCount                   map[string]int
	reached                      map[string][]reach
	// members lists every member with its group, for -members.
	members []string
}

func (r *report) failed() bool {
	return len(r.errs) > 0 || len(r.hubChain) > 0 || len(r.sourceOnly) > 0 || len(r.inventoryOnly) > 0 ||
		len(r.unclassifiedRoutes) > 0 || len(r.staleRoutes) > 0 || len(r.missingMembers) > 0 ||
		len(r.staleMembers) > 0 || len(r.violations) > 0 || len(r.proxy.violations) > 0 || len(r.proxy.errs) > 0
}

func (r *report) violatingRoutes() int {
	seen := map[string]bool{}
	for _, v := range r.violations {
		seen[v.route] = true
	}
	return len(seen)
}

func check(dir string, t target) (*report, error) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  dir,
	}
	pkgs, err := packages.Load(cfg, t.api, t.proxy)
	if err != nil {
		return nil, err
	}
	if packages.PrintErrors(pkgs) > 0 {
		return nil, fmt.Errorf("%s or %s does not type-check", t.api, t.proxy)
	}
	byPath := map[string]*packages.Package{}
	for _, p := range pkgs {
		byPath[p.PkgPath] = p
	}
	apiPkg, proxyPkg := pkgByPattern(pkgs, t.api), pkgByPattern(pkgs, t.proxy)
	if apiPkg == nil || proxyPkg == nil {
		return nil, fmt.Errorf("%s and %s did not both load", t.api, t.proxy)
	}
	rep := &report{classOf: map[string]string{}, classCount: map[string]int{}, reached: map[string][]reach{}}
	if rep.hubChain, err = importChain(dir, apiPkg.PkgPath, t.hub); err != nil {
		return nil, err
	}
	if rep.inventory, err = inventory(apiPkg); err != nil {
		return nil, err
	}
	classes, dupRoutes, err := stringTable(apiPkg, routeTableVar)
	if err != nil {
		return nil, err
	}
	groups, dupMembers, err := stringTable(apiPkg, memberTableVar)
	if err != nil {
		return nil, err
	}
	for _, k := range dupRoutes {
		rep.errs = append(rep.errs, routeTableVar+" lists "+k+" twice")
	}
	for _, k := range dupMembers {
		rep.errs = append(rep.errs, memberTableVar+" lists "+k+" twice")
	}
	for k, c := range classes {
		if _, ok := allowedGroup[c]; !ok {
			rep.errs = append(rep.errs, fmt.Sprintf("%s: %s has class %q, not one of control_plane, session_display, session", routeTableVar, k, c))
		}
	}
	for k, g := range groups {
		if _, ok := groupStrength[g]; !ok {
			rep.errs = append(rep.errs, fmt.Sprintf("%s: %s has group %q, not one of none, read, call", memberTableVar, k, g))
		}
	}

	depsObj, ok := apiPkg.Types.Scope().Lookup(depsType).(*types.TypeName)
	if !ok {
		return nil, fmt.Errorf("%s declares no %s", t.api, depsType)
	}
	deps, ok := depsObj.Type().(*types.Named)
	if !ok {
		return nil, fmt.Errorf("%s.%s is not a named struct", t.api, depsType)
	}
	m := newMembers(apiPkg.Types, apiPkg.TypesInfo, deps, groups)
	rep.missingMembers, rep.staleMembers = m.unclassified()
	for _, k := range sortedKeys(m.keys) {
		g, ok := groups[k]
		if !ok {
			g = groups[parentKey(k)+".*"]
		}
		if g == "" {
			g = "-"
		}
		rep.members = append(rep.members, g+" "+k)
	}

	g := newGraph(apiPkg)
	g.skipStore = func(v *types.Var) bool { return m.vars[v] || m.isDeps(v.Type()) }
	g.collectStores()
	reentry := routerFieldVar(apiPkg)
	if reentry == nil {
		return nil, fmt.Errorf("%s.%s has no field %s: the check cannot see the router re-entered in process", t.api, handlersType, routerField)
	}
	g.sink = func(sel *ast.SelectorExpr, stack []ast.Node) *hit {
		if s := g.info.Selections[sel]; s != nil && s.Obj() == reentry {
			if !isWrite(sel.Sel, append(stack[:len(stack):len(stack)], sel.Sel)) {
				return &hit{what: reentryMemberAt, group: "call", pos: sel.Pos()}
			}
			return nil
		}
		return m.sink(sel, stack)
	}
	g.identSink = m.identSink

	entry, ok := apiPkg.Types.Scope().Lookup(routerEntry).(*types.Func)
	if !ok {
		return nil, fmt.Errorf("%s declares no %s", t.api, routerEntry)
	}
	routes, walkErrs := walkRoutes(g, entry)
	rep.errs = append(rep.errs, walkErrs...)
	found, dup := expand(routes)
	for _, k := range dup {
		rep.errs = append(rep.errs, "route "+k+" is registered twice: the check reads one handler only")
	}
	rep.sourceOnly, rep.inventoryOnly = diffRoutes(found, rep.inventory)

	inInventory := map[string]bool{}
	for _, k := range rep.inventory {
		inInventory[k] = true
		c, ok := classes[k]
		if !ok {
			rep.unclassifiedRoutes = append(rep.unclassifiedRoutes, k)
			continue
		}
		rep.classOf[k] = c
		rep.classCount[c]++
	}
	for k := range classes {
		if !inInventory[k] {
			rep.staleRoutes = append(rep.staleRoutes, k)
		}
	}
	sort.Strings(rep.staleRoutes)

	for _, k := range rep.inventory {
		r, ok := found[k]
		if !ok {
			continue
		}
		exprs := append([]ast.Expr{r.handler}, r.middleware...)
		reaches := dedupe(g.reachFrom(g.startNode(k, exprs)))
		rep.reached[k] = reaches
		class, ok := rep.classOf[k]
		if !ok {
			continue
		}
		limit := groupStrength[allowedGroup[class]]
		for _, rc := range reaches {
			if groupStrength[rc.hit.group] > limit {
				rep.violations = append(rep.violations, violation{route: k, class: class, reach: rc})
			}
		}
	}
	rep.errs = append(rep.errs, g.errs...)
	// A type classified at once must be one whose package cannot reach the
	// hub at all.
	for k, path := range m.wholeTypePackages() {
		chain, err := importChain(dir, path, t.hub)
		if err != nil {
			return nil, err
		}
		if len(chain) > 0 {
			rep.errs = append(rep.errs, fmt.Sprintf("%s classifies all of %s at once, but it imports the hub (%s): classify its methods one by one", k, path, strings.Join(chain, " -> ")))
		}
	}
	rep.proxy = checkProxy(proxyPkg)
	rep.proxy.violations = dedupe(rep.proxy.violations)
	return rep, nil
}

// dedupe keeps the shortest path to each member, ordered by member.
func dedupe(in []reach) []reach {
	best := map[string]reach{}
	for _, r := range in {
		key := r.hit.group + " " + r.hit.what
		if old, ok := best[key]; !ok || len(r.path) < len(old.path) {
			best[key] = r
		}
	}
	out := make([]reach, 0, len(best))
	for _, k := range sortedKeys(best) {
		out = append(out, best[k])
	}
	return out
}

func pkgByPattern(pkgs []*packages.Package, pattern string) *packages.Package {
	for _, p := range pkgs {
		if p.PkgPath == pattern || p.ID == pattern {
			return p
		}
	}
	// A relative pattern (a fixture) loads under its import path; take the
	// package whose path ends like the pattern.
	for _, p := range pkgs {
		if len(pattern) > 1 && pattern[0] == '.' && hasPathSuffix(p.PkgPath, pattern[1:]) {
			return p
		}
	}
	return nil
}

func hasPathSuffix(path, suffix string) bool {
	return len(path) >= len(suffix) && path[len(path)-len(suffix):] == suffix
}

// routerFieldVar is apiHandlers.mux, the router kept for in-process reads.
func routerFieldVar(pkg *packages.Package) *types.Var {
	tn, ok := pkg.Types.Scope().Lookup(handlersType).(*types.TypeName)
	if !ok {
		return nil
	}
	st, ok := tn.Type().Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	return fieldNamed(st, routerField)
}
