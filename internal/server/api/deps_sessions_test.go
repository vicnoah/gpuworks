package api

import (
	"log/slog"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// wholeTypeMembers are the types a "Field.*" entry may classify all at
// once: the replicated database's hundreds of methods and the log's, none
// of which reaches an agent session. Any other type is classified method
// by method, so a method added to it is classified when it is added.
var wholeTypeMembers = []reflect.Type{reflect.TypeOf((*store.Store)(nil)), reflect.TypeOf((*slog.Logger)(nil))}

// depsMembers lists the members of Deps the way scripts/sessionreach does:
// a function is one member; a struct of this package is classified field
// by field; an interface, or any other type with exported methods, method
// by method; anything else is one member. types holds the type under each
// member that has methods.
func depsMembers(prefix string, t reflect.Type, out map[string]bool, types map[string]reflect.Type) {
	apiPkg := reflect.TypeOf(Deps{}).PkgPath()
	switch {
	case t.Kind() == reflect.Func:
		out[prefix] = true
		return
	case t.Kind() == reflect.Struct && t.Name() != "" && t.PkgPath() == apiPkg:
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			name := f.Name
			if prefix != "" {
				name = prefix + "." + name
			}
			depsMembers(name, f.Type, out, types)
		}
		return
	}
	var names []string
	for i := 0; i < t.NumMethod(); i++ {
		if m := t.Method(i); t.Kind() == reflect.Interface || m.IsExported() {
			names = append(names, m.Name)
		}
	}
	if len(names) == 0 {
		out[prefix] = true
		return
	}
	types[prefix] = t
	for _, name := range names {
		out[prefix+"."+name] = true
	}
}

// Every field of Deps, and every method of its interface and concrete
// fields, has a group toward agent sessions (ADR 0126 decision 3): a new
// field or method that wraps the hub cannot go unclassified.
func TestEveryDepsMemberIsClassified(t *testing.T) {
	members, types := map[string]bool{}, map[string]reflect.Type{}
	depsMembers("", reflect.TypeOf(Deps{}), members, types)
	var missing []string
	for m := range members {
		if _, ok := depsMemberGroups[m]; ok {
			continue
		}
		if i := strings.LastIndexByte(m, '.'); i > 0 {
			if _, ok := depsMemberGroups[m[:i]+".*"]; ok {
				continue
			}
		}
		missing = append(missing, m)
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("member %s of Deps has no group: add it to depsMemberGroups (none, read or call)", m)
	}
	for key, group := range depsMemberGroups {
		if !slices.Contains([]memberGroup{memberNone, memberRead, memberCall}, group) {
			t.Errorf("%s has group %q", key, group)
		}
		if field, ok := strings.CutSuffix(key, ".*"); ok {
			typ, has := types[field]
			if !has || !slices.Contains(wholeTypeMembers, typ) {
				t.Errorf("%s classifies a field at once that is not the store or the log: classify its methods one by one", key)
			}
			for m := range members {
				if _, own := depsMemberGroups[m]; own && strings.HasPrefix(m, field+".") {
					t.Errorf("%s is classified both by %s and on its own", m, key)
				}
			}
			continue
		}
		if !members[key] {
			t.Errorf("depsMemberGroups classifies %s, which is no member of Deps", key)
		}
	}
}
