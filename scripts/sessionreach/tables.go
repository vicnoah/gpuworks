package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

// The names the check reads in the api package. A fixture package uses the
// same names.
const (
	routeTableVar   = "routeSessionClasses" // route → class (route_sessions.go)
	memberTableVar  = "depsMemberGroups"    // member → group (deps_sessions.go)
	inventoryConst  = "fullRouteInventory"  // the route inventory (router_inventory_test.go)
	depsType        = "Deps"
	handlersType    = "apiHandlers"
	routerField     = "mux" // the router itself, kept for the assistant's in-process reads
	routerEntry     = "routerAt"
	tunnelerType    = "Tunneler"
	proxyType       = "Proxy"
	classControl    = "control_plane"
	classDisplay    = "session_display"
	classSession    = "session"
	reentryMemberAt = "the router re-entered in process (apiHandlers.mux)"
)

// allowedGroup is the strongest member group a route of each class may reach.
var allowedGroup = map[string]string{classControl: "none", classDisplay: "read", classSession: "call"}

// proxyStarts are where the gateway answers without an instance: the model
// list and the per-key authentication every /v1 request goes through.
var proxyStarts = []string{"ModelsHandler", "authenticate"}

// stringTable reads a package-level map literal of constant strings to
// constant strings.
func stringTable(pkg *packages.Package, name string) (map[string]string, []string, error) {
	for _, file := range prodFiles(pkg) {
		for _, d := range file.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, id := range vs.Names {
					if id.Name != name || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.CompositeLit)
					if !ok {
						return nil, nil, fmt.Errorf("%s is not a map literal", name)
					}
					out := map[string]string{}
					var dup []string
					for _, elt := range lit.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							return nil, nil, fmt.Errorf("%s: an element is not key: value", name)
						}
						k, ok1 := constStringOf(pkg, kv.Key)
						v, ok2 := constStringOf(pkg, kv.Value)
						if !ok1 || !ok2 {
							return nil, nil, fmt.Errorf("%s: %s: key and value must be constants", name, shortPos(pkg.Fset.Position(kv.Pos())))
						}
						if _, seen := out[k]; seen {
							dup = append(dup, k)
						}
						out[k] = v
					}
					return out, dup, nil
				}
			}
		}
	}
	return nil, nil, fmt.Errorf("%s is not declared in %s", name, pkg.PkgPath)
}

func constStringOf(pkg *packages.Package, e ast.Expr) (string, bool) {
	tv, ok := pkg.TypesInfo.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

// inventory reads the route inventory from the package's tests, each line
// as "METHOD /path" without the action the inventory notes beside it.
func inventory(pkg *packages.Package) ([]string, error) {
	if len(pkg.GoFiles) == 0 {
		return nil, fmt.Errorf("%s has no files", pkg.PkgPath)
	}
	dir := filepath.Dir(pkg.GoFiles[0])
	names, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	for _, name := range names {
		src, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		if !strings.Contains(string(src), inventoryConst) {
			continue
		}
		file, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			return nil, err
		}
		for _, d := range file.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, id := range vs.Names {
					if id.Name != inventoryConst || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok {
						return nil, fmt.Errorf("%s is not a string literal", inventoryConst)
					}
					text, err := strconv.Unquote(lit.Value)
					if err != nil {
						return nil, err
					}
					return inventoryLines(text), nil
				}
			}
		}
	}
	return nil, fmt.Errorf("%s is not declared in the tests of %s", inventoryConst, pkg.PkgPath)
}

func inventoryLines(text string) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, " ["); i >= 0 {
			line = line[:i]
		}
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}
