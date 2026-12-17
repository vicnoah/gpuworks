package app

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// agentEntryPoint is the one place that builds the agent of a real node; its
// node-log source is the host's journal unless a process test asks for its
// stand-ins (cmd/gpuworks-agent/fake_runtime.go).
const agentEntryPoint = "cmd/gpuworks-agent/main.go"

// Every agent built anywhere else stands for no machine: a test harness, a
// fleet of simulated nodes, an integration test. Such an agent must say where
// its node logs come from (Config.NodeLogs) or that it simulates a host
// (Config.SimulatedHost); otherwise it follows the test machine's journal
// with one journalctl per agent, which put a thousand-node fleet test's
// machine past load 400. The Config must be written in the New call so this
// guard can read it.
func TestEveryAgentOutsideTheEntryPointSaysWhereItsNodeLogsComeFrom(t *testing.T) {
	checked, err := checkAgentConstructions(repoRoot(t), t.Errorf)
	if err != nil {
		t.Fatal(err)
	}
	// The harnesses known when this guard was written: testenv (2), the
	// fleet host, the integration and dqlite fixtures. Fewer means the walk
	// stopped finding them.
	if checked < 10 {
		t.Fatalf("checked %d agent constructions, want the harnesses' 10 or more", checked)
	}
}

// A directory with its own go.mod is another module (go list ./... leaves it
// out), and one with its own .git is another checkout; neither is this
// repository's code, and a copy of the repository left inside a checkout must
// not decide whether the checkout's tests pass.
func TestAgentConstructionGuardReadsOnlyThisModule(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const bare = "package x\n\nimport \"gpuworks.ai/gpuworks/internal/agent/app\"\n\nvar _ = app.New(app.Config{ServerURL: \"x\"})\n"
	write("go.mod", "module gpuworks.ai/gpuworks\n")
	write("internal/x/x.go", "package x\n\nimport \"gpuworks.ai/gpuworks/internal/agent/app\"\n\nvar _ = app.New(app.Config{NodeLogs: app.NoNodeLogs})\n")
	write("copy/go.mod", "module gpuworks.ai/gpuworks\n")
	write("copy/internal/x/x.go", bare)
	write("copy/deeper/x.go", bare)
	write("checkout/.git", "gitdir: /elsewhere\n")
	write("checkout/internal/x/x.go", bare)

	var errs []string
	checked, err := checkAgentConstructions(root, func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked != 1 || len(errs) != 0 {
		t.Fatalf("checked %d constructions with errors %q; want only internal/x/x.go, read and accepted; copy/ and checkout/ skipped", checked, errs)
	}

	// The same file in a plain subdirectory is this module's code and fails.
	write("internal/y/y.go", bare)
	errs = nil
	checked, err = checkAgentConstructions(root, func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked != 2 || len(errs) != 1 || !strings.HasPrefix(errs[0], filepath.Join("internal", "y", "y.go")+":5:") {
		t.Fatalf("checked %d constructions with errors %q; want internal/y/y.go:5 reported", checked, errs)
	}
}

// checkAgentConstructions reads every Go file of the module rooted at root and
// reports each agent built outside the entry point that does not say where
// its node logs come from. It returns how many constructions it read.
func checkAgentConstructions(root string, errorf func(format string, args ...any)) (int, error) {
	const pkg = "gpuworks.ai/gpuworks/internal/agent/app"
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "artifacts", "vendor", "testdata":
				return filepath.SkipDir
			}
			if path != root && (exists(filepath.Join(path, "go.mod")) || exists(filepath.Join(path, ".git"))) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if rel == agentEntryPoint {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(src), strconv.Quote(pkg)) {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		alias := ""
		for _, imp := range file.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == pkg {
				alias = "app"
				if imp.Name != nil {
					alias = imp.Name.Name
				}
			}
		}
		if alias == "" || alias == "_" {
			return nil
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || !isSelector(call.Fun, alias, "New") || len(call.Args) == 0 {
				return true
			}
			checked++
			pos := fset.Position(call.Pos())
			lit, ok := call.Args[0].(*ast.CompositeLit)
			if !ok || !isSelector(lit.Type, alias, "Config") {
				errorf("%s:%d: %s.New builds an agent from a Config this guard cannot read; write the Config literal in the call", rel, pos.Line, alias)
				return true
			}
			for _, elt := range lit.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok && (key.Name == "NodeLogs" || key.Name == "SimulatedHost") {
						return true
					}
				}
			}
			errorf("%s:%d: an agent outside %s without NodeLogs (or SimulatedHost) follows the test machine's journal; set NodeLogs: %s.NoNodeLogs or a fake", rel, pos.Line, agentEntryPoint, alias)
			return true
		})
		return nil
	})
	return checked, err
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isSelector(expr ast.Expr, pkg, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if data, _ := os.ReadFile(filepath.Join(dir, "go.mod")); strings.Contains(string(data), "module gpuworks.ai/gpuworks\n") {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("repository root not found")
		}
		dir = parent
	}
}
