package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strconv"

	"golang.org/x/tools/go/packages"
)

// graph is the reference graph of one package (ADR 0126 decision 3). Its
// nodes are the functions and methods declared in the package, every
// closure, and two kinds of stand-in:
//
//   - a stored value: the expressions ever written into one variable or
//     struct field of the package, locals included, so that reading it
//     reaches what was stored there wherever that happened (a closure kept
//     in an apiHandlers field when the router was built is reached from
//     every handler that reads the field, a handler held in a local of the
//     router's construction from the route it is registered for);
//   - a route's start: its handler expression and its middleware.
//
// An edge is any reference: a call, a method value, a function value or a
// closure written in the body counts as a call. Building a value of a type
// declared in the package (a composite literal, new(T) or a conversion)
// references every method of that type, so a method that is only ever
// called through an interface is still reached from where its receiver was
// made. Interfaces and function signatures are not otherwise expanded.
type graph struct {
	pkg    *packages.Package
	info   *types.Info
	decls  map[*types.Func]*ast.FuncDecl
	stores map[*types.Var][]ast.Expr
	// methods are the methods with a body declared on each named type.
	methods map[*types.TypeName][]*types.Func
	nodes   map[any]*node
	// errs are the writes the graph cannot follow.
	errs []string
	// sink classifies a selector as a reach of a dependency member; nil for
	// a selector that is none. skipStore keeps a variable's writes out of
	// the stored values (the Deps carrier and the member fields themselves).
	sink      func(sel *ast.SelectorExpr, stack []ast.Node) *hit
	skipStore func(v *types.Var) bool
	// identSink classifies an identifier that is not part of a selector the
	// sink sees: the Deps value used whole, or an interface method named
	// through a method expression.
	identSink func(id *ast.Ident, stack []ast.Node) *hit
}

type node struct {
	label string
	body  []ast.Node
	edges []*node
	hits  []hit
	done  bool
	// stored marks a stored value: reading it runs none of the calls that
	// computed it, only the code it holds (see scan). heldAsCode is a
	// variable of function or interface type, whose value is called through
	// it: building a value of a package type there references its methods.
	stored, heldAsCode bool
}

// hit is one reach found in a node's body.
type hit struct {
	what  string // the member or sink, as printed
	group string // the member's group: none, read or call
	pos   token.Pos
	// whole is the Deps value itself used whole. Stored in a struct (the
	// handlers keep it as a.d) it is not a use: each selection of a
	// member through it is.
	whole bool
}

func newGraph(pkg *packages.Package) *graph {
	g := &graph{
		pkg:     pkg,
		info:    pkg.TypesInfo,
		decls:   map[*types.Func]*ast.FuncDecl{},
		stores:  map[*types.Var][]ast.Expr{},
		methods: map[*types.TypeName][]*types.Func{},
		nodes:   map[any]*node{},
	}
	for _, file := range prodFiles(pkg) {
		for _, d := range file.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn, ok := g.info.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			g.decls[fn] = fd
			if recv := fn.Type().(*types.Signature).Recv(); recv != nil {
				if tn := namedOf(recv.Type()); tn != nil {
					g.methods[tn] = append(g.methods[tn], fn)
				}
			}
		}
	}
	return g
}

// collectStores records every write into a variable or field of the
// package, locals included: an assignment, a declaration, a range, and a
// composite literal's fields. A write into an element (m[k] = v, *p = v)
// or into another package's struct (t.Proxy = v) counts as a write into
// the variable or field it starts from. It runs after skipStore is set.
func (g *graph) collectStores() {
	for _, file := range prodFiles(g.pkg) {
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for i, lhs := range x.Lhs {
					switch {
					case len(x.Rhs) == len(x.Lhs):
						g.storeInto(lhs, x.Rhs[i])
					case len(x.Rhs) == 1:
						g.storeInto(lhs, x.Rhs[0])
					}
				}
			case *ast.ValueSpec:
				for i, name := range x.Names {
					v, ok := g.info.Defs[name].(*types.Var)
					if !ok {
						continue
					}
					switch {
					case i < len(x.Values) && len(x.Values) == len(x.Names):
						g.store(v, x.Values[i])
					case len(x.Values) == 1:
						g.store(v, x.Values[0])
					}
				}
			case *ast.RangeStmt:
				for _, e := range []ast.Expr{x.Key, x.Value} {
					if e != nil {
						g.storeInto(e, x.X)
					}
				}
			case *ast.CompositeLit:
				st, ok := underStruct(g.info.TypeOf(x))
				if !ok {
					return true
				}
				for i, elt := range x.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok {
							if f := fieldNamed(st, id.Name); f != nil {
								g.store(f, kv.Value)
							}
						}
						continue
					}
					if i < st.NumFields() {
						g.store(st.Field(i), elt)
					}
				}
			}
			return true
		})
	}
}

// storeInto records rhs as written into the variable lhs starts from. A
// write the check cannot trace to a variable is an error when what it
// writes can carry code (a function, an interface, a closure).
func (g *graph) storeInto(lhs, rhs ast.Expr) {
	v, ok := g.rootVar(lhs)
	if ok {
		if v != nil {
			g.store(v, rhs)
		}
		return
	}
	if g.carriesCode(rhs) {
		g.errs = append(g.errs, shortPos(g.pkg.Fset.Position(lhs.Pos()))+": a function value is written where the check cannot follow it")
	}
}

// rootVar is the variable or field of this package a written expression
// starts from; nil with ok for the blank identifier and another package's
// variable.
func (g *graph) rootVar(e ast.Expr) (*types.Var, bool) {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		if x.Name == "_" {
			return nil, true
		}
		v, ok := g.info.ObjectOf(x).(*types.Var)
		return v, ok
	case *ast.SelectorExpr:
		if sel := g.info.Selections[x]; sel != nil {
			if sel.Kind() != types.FieldVal {
				return nil, false
			}
			if f := sel.Obj().(*types.Var); f.Pkg() == g.pkg.Types {
				return f, true
			}
			return g.rootVar(x.X)
		}
		v, ok := g.info.Uses[x.Sel].(*types.Var) // another package's variable
		return v, ok
	case *ast.IndexExpr:
		return g.rootVar(x.X)
	case *ast.StarExpr:
		return g.rootVar(x.X)
	}
	return nil, false
}

// carriesCode reports whether e can hold code: its type is a function or an
// interface, or it holds a closure or names a function without calling it.
func (g *graph) carriesCode(e ast.Expr) bool {
	if t := g.info.TypeOf(e); t != nil {
		switch t.Underlying().(type) {
		case *types.Signature, *types.Interface:
			return true
		}
	}
	found := false
	var stack []ast.Node
	ast.Inspect(e, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if _, ok := n.(*ast.FuncLit); ok {
			found = true
			return false
		}
		if id, ok := n.(*ast.Ident); ok {
			if _, isFunc := g.info.Uses[id].(*types.Func); isFunc && !isCallee(id, stack) {
				found = true
			}
		}
		stack = append(stack, n)
		return !found
	})
	return found
}

// isCallee reports whether id is the function a call calls (f() or x.f()).
func isCallee(id *ast.Ident, stack []ast.Node) bool {
	var e ast.Expr = id
	i := len(stack) - 1
	if i >= 0 {
		if sel, ok := stack[i].(*ast.SelectorExpr); ok && sel.Sel == id {
			e, i = sel, i-1
		}
	}
	if i >= 0 {
		if call, ok := stack[i].(*ast.CallExpr); ok && ast.Unparen(call.Fun) == e {
			return true
		}
	}
	return false
}

func (g *graph) store(v *types.Var, e ast.Expr) {
	// Only this package's own variables and fields: another package's
	// variable is not read back through this graph.
	if v.Pkg() != g.pkg.Types || (g.skipStore != nil && g.skipStore(v)) {
		return
	}
	g.stores[v] = append(g.stores[v], e)
}

// funcNode is the node of a declared function or method, nil for one
// without a body in this package.
func (g *graph) funcNode(fn *types.Func) *node {
	fn = fn.Origin()
	decl, ok := g.decls[fn]
	if !ok {
		return nil
	}
	if n, ok := g.nodes[fn]; ok {
		return n
	}
	n := &node{label: funcLabel(fn), body: []ast.Node{decl.Body}}
	g.nodes[fn] = n
	return n
}

func (g *graph) closureNode(lit *ast.FuncLit) *node {
	if n, ok := g.nodes[lit]; ok {
		return n
	}
	pos := g.pkg.Fset.Position(lit.Pos())
	n := &node{label: "func literal at " + shortPos(pos), body: []ast.Node{lit.Body}}
	g.nodes[lit] = n
	return n
}

func (g *graph) storeNode(v *types.Var) *node {
	exprs, ok := g.stores[v]
	if !ok {
		return nil
	}
	if n, ok := g.nodes[v]; ok {
		return n
	}
	n := &node{label: "value stored in " + g.varLabel(v), stored: true, heldAsCode: holdsCode(v.Type())}
	for _, e := range exprs {
		n.body = append(n.body, e)
	}
	g.nodes[v] = n
	return n
}

// startNode is a synthetic node over exprs: a route's handler and middleware.
func (g *graph) startNode(label string, exprs []ast.Expr) *node {
	n := &node{label: label}
	for _, e := range exprs {
		n.body = append(n.body, e)
	}
	return n
}

// scan fills n's edges and hits once.
func (g *graph) scan(n *node) {
	if n.done {
		return
	}
	n.done = true
	seen := map[*node]bool{}
	edge := func(m *node) {
		if m != nil && m != n && !seen[m] {
			seen[m] = true
			n.edges = append(n.edges, m)
		}
	}
	// In a stored value, a call whose result is data (no function and no
	// interface) ran when the value was written: reading the value does
	// not run it again, so the function it calls is skipped. Its arguments
	// are still read, as they may hand code over to what is stored.
	skip := map[ast.Node]bool{}
	for _, root := range n.body {
		var stack []ast.Node
		ast.Inspect(root, func(x ast.Node) bool {
			if x == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if skip[x] {
				return false
			}
			if lit, ok := x.(*ast.FuncLit); ok {
				edge(g.closureNode(lit))
				return false
			}
			if call, ok := x.(*ast.CallExpr); ok && n.stored && !holdsCode(g.info.TypeOf(call)) {
				if tv, ok := g.info.Types[call.Fun]; !ok || !tv.IsType() {
					skip[call.Fun] = true
				}
			}
			stack = append(stack, x)
			switch e := x.(type) {
			case *ast.Ident:
				g.ident(e, stack, edge, n)
			case *ast.SelectorExpr:
				if g.sink != nil {
					if h := g.sink(e, stack); h != nil && !(n.stored && h.whole) {
						n.hits = append(n.hits, *h)
					}
				}
			case *ast.CompositeLit:
				if !n.stored || n.heldAsCode {
					g.constructed(g.info.TypeOf(e), edge)
				}
			case *ast.CallExpr:
				if n.stored && !n.heldAsCode {
					break
				}
				if tv, ok := g.info.Types[e.Fun]; ok && tv.IsType() {
					g.constructed(tv.Type, edge)
				} else if id, ok := ast.Unparen(e.Fun).(*ast.Ident); ok && len(e.Args) == 1 {
					if b, ok := g.info.Uses[id].(*types.Builtin); ok && b.Name() == "new" {
						g.constructed(g.info.TypeOf(e.Args[0]), edge)
					}
				}
			}
			return true
		})
	}
}

func (g *graph) ident(id *ast.Ident, stack []ast.Node, edge func(*node), n *node) {
	if g.identSink != nil {
		if h := g.identSink(id, stack); h != nil && !(n.stored && h.whole) {
			n.hits = append(n.hits, *h)
		}
	}
	switch obj := g.info.Uses[id].(type) {
	case *types.Func:
		edge(g.funcNode(obj))
	case *types.Var:
		if isWrite(id, stack) {
			return
		}
		edge(g.storeNode(obj))
	}
}

// constructed references every method of t's named type when it is
// declared in this package.
func (g *graph) constructed(t types.Type, edge func(*node)) {
	tn := namedOf(t)
	if tn == nil || tn.Pkg() != g.pkg.Types {
		return
	}
	for _, m := range g.methods[tn] {
		edge(g.funcNode(m))
	}
}

// isWrite reports whether id names the field or variable an assignment
// writes or a composite literal keys, rather than a read of it.
func isWrite(id *ast.Ident, stack []ast.Node) bool {
	i := len(stack) - 1 // stack[i] == id
	var target ast.Node = id
	if i >= 1 {
		if sel, ok := stack[i-1].(*ast.SelectorExpr); ok && sel.Sel == id {
			target, i = sel, i-1
		} else if kv, ok := stack[i-1].(*ast.KeyValueExpr); ok && kv.Key == id {
			if i >= 2 {
				if _, ok := stack[i-2].(*ast.CompositeLit); ok {
					return true
				}
			}
		}
	}
	if i >= 1 {
		if as, ok := stack[i-1].(*ast.AssignStmt); ok {
			for _, l := range as.Lhs {
				if ast.Unparen(l) == target {
					return true
				}
			}
		}
	}
	return false
}

// path is a breadth-first search from start that returns, for every hit
// reached, the shortest chain of node labels that leads to it.
type reach struct {
	hit  hit
	path []string
}

func (g *graph) reachFrom(start *node) []reach {
	type item struct {
		n    *node
		prev *item
	}
	labels := func(it *item) []string {
		var out []string
		for ; it != nil; it = it.prev {
			out = append(out, it.n.label)
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		return out
	}
	var out []reach
	seen := map[*node]bool{start: true}
	queue := []*item{{n: start}}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		g.scan(it.n)
		for _, h := range it.n.hits {
			out = append(out, reach{hit: h, path: labels(it)})
		}
		for _, m := range it.n.edges {
			if !seen[m] {
				seen[m] = true
				queue = append(queue, &item{n: m, prev: it})
			}
		}
	}
	return out
}

func prodFiles(pkg *packages.Package) []*ast.File {
	var out []*ast.File
	for _, f := range pkg.Syntax {
		name := pkg.Fset.Position(f.Pos()).Filename
		if len(name) > 8 && name[len(name)-8:] == "_test.go" {
			continue
		}
		out = append(out, f)
	}
	return out
}

func namedOf(t types.Type) *types.TypeName {
	if t == nil {
		return nil
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		return n.Origin().Obj()
	}
	return nil
}

func underStruct(t types.Type) (*types.Struct, bool) {
	if t == nil {
		return nil, false
	}
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	return st, ok
}

func fieldNamed(st *types.Struct, name string) *types.Var {
	for i := 0; i < st.NumFields(); i++ {
		if st.Field(i).Name() == name {
			return st.Field(i)
		}
	}
	return nil
}

func funcLabel(fn *types.Func) string {
	sig := fn.Type().(*types.Signature)
	if recv := sig.Recv(); recv != nil {
		t := recv.Type()
		star := ""
		if p, ok := t.(*types.Pointer); ok {
			t, star = p.Elem(), "*"
		}
		if tn := namedOf(t); tn != nil {
			return "(" + star + tn.Name() + ")." + fn.Name()
		}
	}
	return fn.Name()
}

func (g *graph) varLabel(v *types.Var) string {
	kind := "var "
	if v.IsField() {
		kind = "field "
	}
	return kind + v.Name() + " (" + shortPos(g.pkg.Fset.Position(v.Pos())) + ")"
}

func shortPos(p token.Position) string {
	name := p.Filename
	for i := len(name) - 1; i >= 0; i-- {
		if name[i] == '/' {
			name = name[i+1:]
			break
		}
	}
	return name + ":" + strconv.Itoa(p.Line)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// holdsCode reports whether a value of type t can be code to run later: a
// function, or an interface other than error.
func holdsCode(t types.Type) bool {
	switch u := t.(type) {
	case nil:
		return false
	case *types.Tuple:
		for i := 0; i < u.Len(); i++ {
			if holdsCode(u.At(i).Type()) {
				return true
			}
		}
		return false
	}
	if types.Identical(t, types.Universe.Lookup("error").Type()) {
		return false
	}
	switch t.Underlying().(type) {
	case *types.Signature, *types.Interface:
		return true
	}
	return false
}
