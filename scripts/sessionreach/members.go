package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strings"
)

// Groups of a dependency member (ADR 0126 decision 3), weakest first.
var groupStrength = map[string]int{"none": 0, "read": 1, "call": 2}

// members is the API's dependency member table (depsMemberGroups in
// internal/server/api/deps_sessions.go) next to the members the Deps type
// actually has.
type members struct {
	info *types.Info
	deps *types.Named
	// groups is the table: member key → group. A key "X.*" classifies
	// every method of field X at once.
	groups map[string]string
	// keys are the members the Deps type has, by the table's rules.
	keys map[string]bool
	// fields are Deps' own fields; vars every field of Deps and of the
	// structs it is classified through.
	fields map[*types.Var]string
	vars   map[*types.Var]bool
	// typeOf is the type of each member classified method by method.
	typeOf map[string]types.Type
}

func newMembers(api *types.Package, info *types.Info, deps *types.Named, groups map[string]string) *members {
	m := &members{info: info, deps: deps, groups: groups, keys: map[string]bool{}, fields: map[*types.Var]string{}, vars: map[*types.Var]bool{}, typeOf: map[string]types.Type{}}
	st := deps.Underlying().(*types.Struct)
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		m.fields[f] = f.Name()
		m.vars[f] = true
		m.enumerate(api, f.Name(), f.Type())
	}
	return m
}

// enumerate lists the members under key, the way the completeness test in
// the api package lists them by reflection: a function is one member; a
// struct declared in the api package is classified field by field; an
// interface method by method; any other type with exported methods method
// by method; anything else is one member.
func (m *members) enumerate(api *types.Package, key string, t types.Type) {
	if _, ok := t.Underlying().(*types.Signature); ok {
		m.keys[key] = true
		return
	}
	if n, ok := types.Unalias(t).(*types.Named); ok && n.Obj().Pkg() == api {
		if st, ok := n.Underlying().(*types.Struct); ok {
			for i := 0; i < st.NumFields(); i++ {
				f := st.Field(i)
				m.vars[f] = true
				m.enumerate(api, key+"."+f.Name(), f.Type())
			}
			return
		}
	}
	var names []string
	if iface, ok := t.Underlying().(*types.Interface); ok {
		for i := 0; i < iface.NumMethods(); i++ {
			names = append(names, iface.Method(i).Name())
		}
	} else {
		ms := types.NewMethodSet(t)
		for i := 0; i < ms.Len(); i++ {
			if fn := ms.At(i).Obj(); fn.Exported() {
				names = append(names, fn.Name())
			}
		}
	}
	if len(names) == 0 {
		m.keys[key] = true
		return
	}
	m.typeOf[key] = t
	for _, name := range names {
		m.keys[key+"."+name] = true
	}
}

// unclassified are the members with no group, and stale the table keys
// that name no member.
func (m *members) unclassified() (missing, stale []string) {
	for k := range m.keys {
		if _, ok := m.groups[k]; ok {
			continue
		}
		if _, ok := m.groups[parentKey(k)+".*"]; ok && parentKey(k) != "" {
			continue
		}
		missing = append(missing, k)
	}
	for k := range m.groups {
		if strings.HasSuffix(k, ".*") {
			if !m.hasChildren(strings.TrimSuffix(k, ".*")) {
				stale = append(stale, k)
			}
			continue
		}
		if !m.keys[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	return missing, stale
}

func (m *members) hasChildren(key string) bool {
	for k := range m.keys {
		if strings.HasPrefix(k, key+".") {
			return true
		}
	}
	return false
}

func parentKey(k string) string {
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		return k[:i]
	}
	return ""
}

// strongest is the strongest group under key: the group a whole use of
// key counts as. The empty key is the whole of Deps.
func (m *members) strongest(key string) string {
	best := ""
	for k, g := range m.groups {
		if key == "" || k == key || strings.HasPrefix(k, key+".") {
			if best == "" || groupStrength[g] > groupStrength[best] {
				best = g
			}
		}
	}
	if best == "" {
		// A member the table does not know reaches the strongest group:
		// the completeness count reports it as well.
		return "call"
	}
	return best
}

func (m *members) isPrefix(key string) bool {
	for k := range m.groups {
		if strings.HasPrefix(k, key+".") {
			return true
		}
	}
	return false
}

// sink reports a selection of a Deps field: following the selectors above
// it to the member it names, or counting a whole use of the field at the
// strongest group under it. Comparing the member with nil reaches nothing.
func (m *members) sink(sel *ast.SelectorExpr, stack []ast.Node) *hit {
	if m.isDeps(m.info.TypeOf(sel)) {
		return m.wholeDeps(sel, stack)
	}
	s := m.info.Selections[sel]
	if s == nil || s.Kind() != types.FieldVal {
		return nil
	}
	key, ok := m.fields[s.Obj().(*types.Var)]
	if !ok {
		return nil
	}
	var cur ast.Expr = sel
	i := len(stack) - 1
	for i >= 1 {
		p, ok := stack[i-1].(*ast.SelectorExpr)
		if !ok || p.X != cur {
			break
		}
		next := key + "." + p.Sel.Name
		if _, ok := m.groups[next]; ok || m.isPrefix(next) {
			key, cur, i = next, p, i-1
			continue
		}
		if g, ok := m.groups[key+".*"]; ok {
			if i >= 2 && isNilCompare(stack[i-2], p) {
				return nil
			}
			return &hit{what: next, group: g, pos: p.Pos()}
		}
		break
	}
	if i >= 1 && isNilCompare(stack[i-1], cur) {
		return nil
	}
	if g, ok := m.groups[key]; ok {
		return &hit{what: key, group: g, pos: cur.Pos()}
	}
	return &hit{what: key + " (used whole)", group: m.strongest(key), pos: cur.Pos()}
}

// identSink reports the Deps value itself used whole: passed on, stored or
// copied rather than having a field selected.
func (m *members) identSink(id *ast.Ident, stack []ast.Node) *hit {
	if _, ok := m.info.Uses[id].(*types.Var); !ok || !m.isDeps(m.info.TypeOf(id)) {
		return nil
	}
	if i := len(stack) - 1; i >= 1 {
		if p, ok := stack[i-1].(*ast.SelectorExpr); ok && p.Sel == id {
			return nil // the selector a.d is looked at by sink
		}
		if kv, ok := stack[i-1].(*ast.KeyValueExpr); ok && kv.Key == id {
			return nil
		}
	}
	return m.wholeDeps(id, stack)
}

func (m *members) wholeDeps(e ast.Expr, stack []ast.Node) *hit {
	if i := len(stack) - 1; i >= 1 {
		if p, ok := stack[i-1].(*ast.SelectorExpr); ok && p.X == e {
			if s := m.info.Selections[p]; s != nil && s.Kind() == types.FieldVal {
				return nil // a field of it is selected: sink follows that one
			}
		}
		if as, ok := stack[i-1].(*ast.AssignStmt); ok {
			for _, l := range as.Lhs {
				if l == e {
					return nil // written, not used
				}
			}
		}
	}
	return &hit{what: "Deps (used whole)", group: m.strongest(""), pos: e.Pos(), whole: true}
}

func (m *members) isDeps(t types.Type) bool {
	if t == nil {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	return types.Identical(t, m.deps)
}

// isNilCompare reports whether parent compares e with nil.
func isNilCompare(parent ast.Node, e ast.Expr) bool {
	b, ok := parent.(*ast.BinaryExpr)
	if !ok || (b.Op != token.EQL && b.Op != token.NEQ) {
		return false
	}
	other := b.X
	if b.X == e {
		other = b.Y
	} else if b.Y != e {
		return false
	}
	id, ok := ast.Unparen(other).(*ast.Ident)
	return ok && id.Name == "nil"
}

// wholeTypePackages are the packages of the types a "Field.*" entry
// classifies at once, by entry.
func (m *members) wholeTypePackages() map[string]string {
	out := map[string]string{}
	for k := range m.groups {
		field, ok := strings.CutSuffix(k, ".*")
		if !ok {
			continue
		}
		if tn := namedOf(m.typeOf[field]); tn != nil && tn.Pkg() != nil {
			out[k] = tn.Pkg().Path()
		}
	}
	return out
}
