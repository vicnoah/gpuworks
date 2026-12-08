package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"
	"net/http"
	"sort"
	"strings"
)

// chiMethods are the methods chi registers a Handle for, in the order
// chi.Walk lists them (the standard nine and QUERY, which the server
// registers).
var chiMethods = []string{"CONNECT", "DELETE", "GET", "HEAD", "OPTIONS", "PATCH", "POST", "PUT", "QUERY", "TRACE"}

// extensionMounts are the registrations that mount what a separately built
// server or a plugin adds. The route inventory is built without any, and
// those routes are classified where they are built (ADR 0126 decision 3).
var extensionMounts = map[string]bool{"mountExtensions": true, "mountDynamic": true}

// route is one registration read from the source.
type route struct {
	method, pattern string
	handler         ast.Expr
	middleware      []ast.Expr
}

func (r route) key() string { return r.method + " " + r.pattern }

// routerState is what the walk knows of a router value: the prefix its
// routes get and the middleware they run behind.
type routerState struct {
	prefix     string
	middleware []ast.Expr
}

func (s *routerState) with(mw []ast.Expr) *routerState {
	return &routerState{prefix: s.prefix, middleware: append(append([]ast.Expr(nil), s.middleware...), mw...)}
}

// routeWalker reads the registrations from the router's construction:
// nested Route prefixes, Group and With, helpers that take the router as
// an argument, and the shorthands of every method. A registration it does
// not recognise is an error, never skipped.
type routeWalker struct {
	g      *graph
	routes []route
	errs   []string
	active map[*types.Func]bool
}

func walkRoutes(g *graph, entry *types.Func) ([]route, []string) {
	w := &routeWalker{g: g, active: map[*types.Func]bool{}}
	decl, ok := g.decls[entry]
	if !ok {
		return nil, []string{"the router's construction " + entry.Name() + " has no body"}
	}
	w.block(decl.Body, map[types.Object]*routerState{})
	return w.routes, w.errs
}

func (w *routeWalker) errorf(at ast.Node, format string, args ...any) {
	pos := w.g.pkg.Fset.Position(at.Pos())
	w.errs = append(w.errs, shortPos(pos)+": "+fmt.Sprintf(format, args...))
}

func (w *routeWalker) block(b *ast.BlockStmt, env map[types.Object]*routerState) {
	if b == nil {
		return
	}
	for _, st := range b.List {
		w.stmt(st, env)
	}
}

func (w *routeWalker) stmt(st ast.Stmt, env map[types.Object]*routerState) {
	switch s := st.(type) {
	case *ast.ExprStmt:
		if call, ok := s.X.(*ast.CallExpr); ok {
			w.call(call, env)
		}
	case *ast.AssignStmt:
		for i, lhs := range s.Lhs {
			if i >= len(s.Rhs) {
				break
			}
			if rs := w.eval(s.Rhs[i], env); rs != nil {
				if id, ok := lhs.(*ast.Ident); ok {
					env[w.g.info.ObjectOf(id)] = rs
				}
			}
		}
	case *ast.DeclStmt:
		gd, ok := s.Decl.(*ast.GenDecl)
		if !ok {
			return
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					if rs := w.eval(vs.Values[i], env); rs != nil {
						env[w.g.info.Defs[name]] = rs
					}
				}
			}
		}
	case *ast.IfStmt:
		w.block(s.Body, env)
		if s.Else != nil {
			w.stmt(s.Else, env)
		}
	case *ast.BlockStmt:
		w.block(s, env)
	case *ast.ForStmt:
		w.block(s.Body, env)
	case *ast.RangeStmt:
		w.block(s.Body, env)
	case *ast.SwitchStmt:
		w.clauses(s.Body, env)
	case *ast.TypeSwitchStmt:
		w.clauses(s.Body, env)
	case *ast.SelectStmt:
		w.clauses(s.Body, env)
	case *ast.LabeledStmt:
		w.stmt(s.Stmt, env)
	case *ast.ReturnStmt:
		// Handing the built router back registers nothing; a call on it
		// in a return might.
		for _, res := range s.Results {
			if _, call := ast.Unparen(res).(*ast.CallExpr); call && w.usesRouter(res, env) {
				w.errorf(res, "a router is used in a statement the check does not read")
			}
		}
	default:
		// go, defer, return, send and the rest: none may use a router,
		// or a registration would pass unread.
		if w.usesRouter(st, env) {
			w.errorf(st, "a router is used in a statement the check does not read")
		}
	}
}

func (w *routeWalker) clauses(body *ast.BlockStmt, env map[types.Object]*routerState) {
	for _, c := range body.List {
		switch cc := c.(type) {
		case *ast.CaseClause:
			for _, st := range cc.Body {
				w.stmt(st, env)
			}
		case *ast.CommClause:
			for _, st := range cc.Body {
				w.stmt(st, env)
			}
		}
	}
}

func (w *routeWalker) usesRouter(n ast.Node, env map[types.Object]*routerState) bool {
	found := false
	ast.Inspect(n, func(x ast.Node) bool {
		if id, ok := x.(*ast.Ident); ok && env[w.g.info.ObjectOf(id)] != nil {
			found = true
		}
		return !found
	})
	return found
}

// eval is the router an expression denotes, nil when it is none.
func (w *routeWalker) eval(e ast.Expr, env map[types.Object]*routerState) *routerState {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return env[w.g.info.ObjectOf(x)]
	case *ast.UnaryExpr:
		return w.eval(x.X, env)
	case *ast.CompositeLit:
		// A value wrapping a router (coreRoutes{Router: sub, ...}) routes
		// as the router it wraps.
		for _, elt := range x.Elts {
			v := elt
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				v = kv.Value
			}
			if rs := w.eval(v, env); rs != nil {
				return rs
			}
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if fn, ok := w.g.info.Uses[sel.Sel].(*types.Func); ok && fn.Name() == "NewRouter" && fn.Pkg() != nil && strings.HasSuffix(fn.Pkg().Path(), "go-chi/chi/v5") {
				return &routerState{}
			}
			if sel.Sel.Name == "With" {
				if rs := w.eval(sel.X, env); rs != nil {
					return rs.with(x.Args)
				}
			}
		}
	}
	return nil
}

var shorthands = map[string]string{
	"Get": http.MethodGet, "Post": http.MethodPost, "Put": http.MethodPut, "Patch": http.MethodPatch,
	"Delete": http.MethodDelete, "Head": http.MethodHead, "Options": http.MethodOptions,
	"Connect": http.MethodConnect, "Trace": http.MethodTrace,
}

func (w *routeWalker) call(call *ast.CallExpr, env map[types.Object]*routerState) {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if rs := w.eval(sel.X, env); rs != nil {
			w.routerCall(call, sel, rs, env)
			return
		}
	}
	// A helper the router is passed to registers on it.
	for i, arg := range call.Args {
		rs := w.eval(arg, env)
		if rs == nil {
			continue
		}
		fn := calleeFunc(w.g.info, call.Fun)
		if fn == nil {
			w.errorf(call, "the router is passed to a function the check cannot follow")
			return
		}
		if extensionMounts[fn.Name()] {
			return
		}
		decl, ok := w.g.decls[fn.Origin()]
		if !ok {
			w.errorf(call, "the router is passed to %s, which has no body in this package", fn.Name())
			return
		}
		if w.active[fn.Origin()] {
			return
		}
		w.active[fn.Origin()] = true
		inner := map[types.Object]*routerState{}
		params := paramObjects(w.g.info, decl)
		if i < len(params) {
			inner[params[i]] = rs
		}
		w.block(decl.Body, inner)
		delete(w.active, fn.Origin())
		return
	}
}

func (w *routeWalker) routerCall(call *ast.CallExpr, sel *ast.SelectorExpr, rs *routerState, env map[types.Object]*routerState) {
	name := sel.Sel.Name
	add := func(method string, pattern, handler ast.Expr) {
		p, ok := w.constString(pattern)
		if !ok {
			w.errorf(pattern, "the route's pattern is not a constant")
			return
		}
		w.routes = append(w.routes, route{method: method, pattern: rs.prefix + p, handler: handler, middleware: rs.middleware})
	}
	switch {
	case shorthands[name] != "" && len(call.Args) == 2:
		add(shorthands[name], call.Args[0], call.Args[1])
	case (name == "Method" || name == "MethodFunc") && len(call.Args) == 3:
		m, ok := w.constString(call.Args[0])
		if !ok {
			w.errorf(call, "the route's method is not a constant")
			return
		}
		add(strings.ToUpper(m), call.Args[1], call.Args[2])
	case (name == "Handle" || name == "HandleFunc") && len(call.Args) == 2:
		add("*", call.Args[0], call.Args[1])
	case name == "Use":
		rs.middleware = append(rs.middleware, call.Args...)
	case name == "Group" && len(call.Args) == 1:
		w.inline(call.Args[0], rs.with(nil), env)
	case name == "Route" && len(call.Args) == 2:
		p, ok := w.constString(call.Args[0])
		if !ok {
			w.errorf(call, "the route group's prefix is not a constant")
			return
		}
		inner := rs.with(nil)
		inner.prefix += p
		w.inline(call.Args[1], inner, env)
	case name == "NotFound" || name == "MethodNotAllowed":
	default:
		w.errorf(call, "router call %s is not one the check reads", name)
	}
}

// inline walks a func(chi.Router) literal with its parameter bound to rs.
func (w *routeWalker) inline(fn ast.Expr, rs *routerState, env map[types.Object]*routerState) {
	lit, ok := ast.Unparen(fn).(*ast.FuncLit)
	if !ok || len(lit.Type.Params.List) != 1 || len(lit.Type.Params.List[0].Names) != 1 {
		w.errorf(fn, "a route group is registered with something other than a func(chi.Router) literal")
		return
	}
	inner := make(map[types.Object]*routerState, len(env)+1)
	for k, v := range env {
		inner[k] = v
	}
	inner[w.g.info.Defs[lit.Type.Params.List[0].Names[0]]] = rs
	w.block(lit.Body, inner)
}

func (w *routeWalker) constString(e ast.Expr) (string, bool) {
	tv, ok := w.g.info.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

func calleeFunc(info *types.Info, fun ast.Expr) *types.Func {
	switch f := ast.Unparen(fun).(type) {
	case *ast.Ident:
		fn, _ := info.Uses[f].(*types.Func)
		return fn
	case *ast.SelectorExpr:
		fn, _ := info.Uses[f.Sel].(*types.Func)
		return fn
	case *ast.IndexExpr:
		return calleeFunc(info, f.X)
	}
	return nil
}

func paramObjects(info *types.Info, decl *ast.FuncDecl) []types.Object {
	var out []types.Object
	for _, field := range decl.Type.Params.List {
		for _, name := range field.Names {
			out = append(out, info.Defs[name])
		}
	}
	return out
}

// expand lists each registration under the keys the inventory uses: a
// Handle under every method chi serves it for. A key registered twice is
// returned in dup: the check would read only one of its handlers.
func expand(routes []route) (out map[string]route, dup []string) {
	out = map[string]route{}
	add := func(r route) {
		if _, seen := out[r.key()]; seen {
			dup = append(dup, r.key())
		}
		out[r.key()] = r
	}
	for _, r := range routes {
		if r.method != "*" {
			add(r)
			continue
		}
		for _, m := range chiMethods {
			rr := r
			rr.method = m
			add(rr)
		}
	}
	sort.Strings(dup)
	return out, dup
}

// diffRoutes compares the registrations read from the source with the
// inventory.
func diffRoutes(found map[string]route, inventory []string) (onlySource, onlyInventory []string) {
	inv := map[string]bool{}
	for _, k := range inventory {
		inv[k] = true
		if _, ok := found[k]; !ok {
			onlyInventory = append(onlyInventory, k)
		}
	}
	for k := range found {
		if !inv[k] {
			onlySource = append(onlySource, k)
		}
	}
	sort.Strings(onlySource)
	sort.Strings(onlyInventory)
	return onlySource, onlyInventory
}
