package api

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// packageFuncs are the function declarations with a body in this package's
// source, tests left out.
func packageFuncs(t *testing.T) []*ast.FuncDecl {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []*ast.FuncDecl
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				out = append(out, fn)
			}
		}
	}
	return out
}

// upgradingFuncs are the functions and methods of this package that upgrade
// a request to a WebSocket (websocket.Accept), directly or by calling
// another function or method of the package, by name. Only calls count: a
// method value handed to the router is not a call.
func upgradingFuncs(t *testing.T) map[string]bool {
	t.Helper()
	calls := map[string]map[string]bool{}
	upgrading := map[string]bool{}
	for _, fn := range packageFuncs(t) {
		caller := fn.Name.Name
		if calls[caller] == nil {
			calls[caller] = map[string]bool{}
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch f := call.Fun.(type) {
			case *ast.Ident:
				calls[caller][f.Name] = true
			case *ast.SelectorExpr:
				x, ok := f.X.(*ast.Ident)
				switch {
				case ok && x.Name == "websocket" && f.Sel.Name == "Accept":
					upgrading[caller] = true
				case ok:
					calls[caller][f.Sel.Name] = true
				}
			}
			return true
		})
	}
	for changed := true; changed; {
		changed = false
		for caller, callees := range calls {
			if upgrading[caller] {
				continue
			}
			for callee := range callees {
				if upgrading[callee] {
					upgrading[caller], changed = true, true
					break
				}
			}
		}
	}
	return upgrading
}

// mountedHandlers are the routes the package's source mounts on a method
// value - r.Get(pattern, a.handler), whatever middleware r carries - by
// method and pattern as written, relative to the router they are mounted
// on, with the method's name.
func mountedHandlers(t *testing.T) map[[2]string]string {
	t.Helper()
	methods := map[string]string{"Get": http.MethodGet, "Post": http.MethodPost, "Put": http.MethodPut, "Patch": http.MethodPatch, "Delete": http.MethodDelete}
	out := map[[2]string]string{}
	for _, fn := range packageFuncs(t) {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			method, known := methods[sel.Sel.Name]
			lit, isLit := call.Args[0].(*ast.BasicLit)
			handler, isMethod := call.Args[1].(*ast.SelectorExpr)
			if !known || !isLit || lit.Kind != token.STRING || !isMethod {
				return true
			}
			pattern, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			out[[2]string{method, pattern}] = handler.Sel.Name
			return true
		})
	}
	return out
}

// A route that upgrades to a WebSocket opens a session - a shell, a stream
// in both directions - and no GET that does is a read: it takes a login
// session only (sessionOnly), or its effect is registered
// (credentialReads), so that no platform token reaches it by being a GET.
// The handlers are found in this package's source by what they call
// (websocket.Accept, through any function of the package), so a new one
// fails here until it is placed (GWKS-1020). The hub's two upgrades (the
// agents' connection and the relay between members) authenticate the
// agent, not a management identity, and are not mounted here.
//
// What the scan does not see: a handler mounted as a function literal or
// built by a function (only r.Get(pattern, a.method) is read), and a handler
// whose upgrade happens in another package's function. A route like that is
// placed by review, as before.
//
//	go test ./internal/server/api -run '^TestEveryUpgradingRouteTakesOnlyASession$' -count=1
func TestEveryUpgradingRouteTakesOnlyASession(t *testing.T) {
	upgrading := upgradingFuncs(t)
	if !upgrading["nodeTerminal"] {
		t.Fatalf("the terminal's handler is not found upgrading (found %v): the source scan lost it", upgrading)
	}
	mounted := mountedHandlers(t)
	rig := newTokenRig(t, withEveryCoreMount)
	t.Cleanup(func() { _ = rig.st.Close() })
	write := rig.mint("write")
	checked := map[string]bool{}
	for _, route := range inventoryRoutes(t, rig.h) {
		method, pattern := route[0], route[1]
		for at, handler := range mounted {
			if at[0] != method || !upgrading[handler] || !strings.HasSuffix(pattern, at[1]) {
				continue
			}
			checked[handler] = true
			if routeEffect(method, pattern, nil) != effectRead {
				continue
			}
			status, code := routeAnswerStatus(t, rig, write, method, pattern)
			if status != http.StatusForbidden || code != ErrorPlatformTokenNotAllowed {
				t.Errorf("%s %s (%s) upgrades to a WebSocket and answers a write token %d %s: mount it under sessionOnly, or register its effect", method, pattern, handler, status, code)
			}
		}
	}
	for at, handler := range mounted {
		if upgrading[handler] && !checked[handler] {
			t.Errorf("%s upgrades to a WebSocket and is mounted at %s %s, which no route of the inventory ends with", handler, at[0], at[1])
		}
	}
	if !checked["nodeTerminal"] {
		t.Fatal("the terminal's route was not checked: the route scan lost it")
	}
}

// routeAnswerStatus is routeAnswer split into the status and the code.
func routeAnswerStatus(t *testing.T, rig *tokenRig, bearer, method, pattern string) (int, string) {
	t.Helper()
	var status int
	var code string
	answer := routeAnswer(t, rig, bearer, method, pattern)
	if _, err := fmt.Sscan(answer, &status, &code); err != nil {
		t.Fatalf("answer %q: %v", answer, err)
	}
	return status, code
}
