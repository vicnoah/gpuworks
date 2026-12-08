package main

import (
	"go/ast"
	"go/types"
	"sort"

	"golang.org/x/tools/go/packages"
)

// proxyCheck walks the gateway package from the model list and the per-key
// authentication. Neither may select a field of type Tunneler or call a
// Tunneler method: the only way the gateway reaches an agent (ADR 0126
// decision 3).
type proxyResult struct {
	fields     []string // the Tunneler fields the package declares
	violations []reach
	errs       []string
}

func checkProxy(pkg *packages.Package) proxyResult {
	var res proxyResult
	obj, ok := pkg.Types.Scope().Lookup(tunnelerType).(*types.TypeName)
	if !ok {
		res.errs = append(res.errs, pkg.PkgPath+" declares no "+tunnelerType)
		return res
	}
	tunneler := obj.Type()
	isTunneler := func(t types.Type) bool { return t != nil && types.Identical(t, tunneler) }

	// The fields that hold one, by their struct's name.
	for _, name := range pkg.Types.Scope().Names() {
		tn, ok := pkg.Types.Scope().Lookup(name).(*types.TypeName)
		if !ok {
			continue
		}
		st, ok := tn.Type().Underlying().(*types.Struct)
		if !ok {
			continue
		}
		for i := 0; i < st.NumFields(); i++ {
			if isTunneler(st.Field(i).Type()) {
				res.fields = append(res.fields, name+"."+st.Field(i).Name())
			}
		}
	}
	sort.Strings(res.fields)

	g := newGraph(pkg)
	g.collectStores()
	g.sink = func(sel *ast.SelectorExpr, stack []ast.Node) *hit {
		s := g.info.Selections[sel]
		if s == nil {
			return nil
		}
		switch {
		case s.Kind() == types.FieldVal && isTunneler(s.Obj().Type()):
			if i := len(stack) - 1; i >= 1 && isNilCompare(stack[i-1], sel) {
				return nil
			}
			return &hit{what: "field " + sel.Sel.Name + " of type " + tunnelerType, group: "call", pos: sel.Pos()}
		case s.Kind() != types.FieldVal && isTunneler(s.Recv()):
			return &hit{what: tunnelerType + "." + sel.Sel.Name, group: "call", pos: sel.Pos()}
		}
		return nil
	}
	g.identSink = func(id *ast.Ident, _ []ast.Node) *hit {
		fn, ok := g.info.Uses[id].(*types.Func)
		if !ok {
			return nil
		}
		if recv := fn.Type().(*types.Signature).Recv(); recv != nil && isTunneler(recv.Type()) {
			return &hit{what: tunnelerType + "." + fn.Name(), group: "call", pos: id.Pos()}
		}
		return nil
	}

	proxyObj, ok := pkg.Types.Scope().Lookup(proxyType).(*types.TypeName)
	if !ok {
		res.errs = append(res.errs, pkg.PkgPath+" declares no "+proxyType)
		return res
	}
	for _, name := range proxyStarts {
		m, _, _ := types.LookupFieldOrMethod(types.NewPointer(proxyObj.Type()), true, pkg.Types, name)
		fn, ok := m.(*types.Func)
		if !ok || g.funcNode(fn) == nil {
			res.errs = append(res.errs, "the gateway's "+name+" is not a method of "+proxyType+" with a body")
			continue
		}
		res.violations = append(res.violations, g.reachFrom(g.funcNode(fn))...)
	}
	res.errs = append(res.errs, g.errs...)
	return res
}
