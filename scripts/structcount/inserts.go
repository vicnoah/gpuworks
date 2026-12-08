package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/tools/go/packages"
	"gorm.io/gorm/schema"
)

// gormInserters are the methods of *gorm.DB that can insert a row: Save
// inserts a row whose primary key is zero, FirstOrCreate one it does not
// find.
var gormInserters = map[string]bool{"Create": true, "CreateInBatches": true, "Save": true, "FirstOrCreate": true}

// inserts counts, over the package in dir, the calls of a gorm.DB inserter
// that write a row of one of the entity types (the row given, or a Model of
// the type further up the chain for a map row) outside the functions in
// allow, named as "file.go:function" (a method by its name alone). Files
// whose base name matches skip are not read. The package is loaded once
// without build tags and once with tags when it is not empty; a call is
// counted once if both builds hold it. report gets each one.
//
// It is the store's half of the budget that only the deployment package's
// create and clone use cases make deployments (ADR 0099 decision 3): every
// insert of a Deployment in the store is the tenant handle's create.
func inserts(dir string, entities, allow map[string]bool, skip *regexp.Regexp, tags string, report func(string)) (int, error) {
	found := map[string]bool{}
	builds := []string{""}
	if tags != "" {
		builds = append(builds, tags)
	}
	seenAllowed := map[string]bool{}
	for _, build := range builds {
		cfg := &packages.Config{
			Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
			Dir:  dir,
			Env:  append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0"),
		}
		if build != "" {
			cfg.BuildFlags = []string{"-tags=" + build}
		}
		pkgs, err := packages.Load(cfg, ".")
		if err != nil {
			return 0, err
		}
		if len(pkgs) != 1 {
			return 0, fmt.Errorf("%s: want one package, got %d", dir, len(pkgs))
		}
		pkg := pkgs[0]
		if len(pkg.Errors) > 0 {
			return 0, fmt.Errorf("%s does not type-check: %v", dir, pkg.Errors[0])
		}
		for name := range entities {
			if obj, ok := pkg.Types.Scope().Lookup(name).(*types.TypeName); !ok || obj == nil {
				return 0, fmt.Errorf("entity type %s not found in %s", name, dir)
			}
		}
		q := &queryScan{pkg: pkg, entities: entities}
		for _, file := range pkg.Syntax {
			path := pkg.Fset.Position(file.Pos()).Filename
			base := filepath.Base(path)
			if skip != nil && skip.MatchString(base) {
				continue
			}
			q.assigned = assignments(file, pkg.TypesInfo)
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				where := base + ":" + fn.Name.Name
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					entity := q.inserted(call)
					if entity == "" {
						return true
					}
					if allow[where] {
						seenAllowed[where] = true
						return true
					}
					pos := pkg.Fset.Position(call.Pos())
					found[fmt.Sprintf("%s:%d: insert of %s in %s", base, pos.Line, entity, fn.Name.Name)] = true
					return true
				})
			}
		}
	}
	// An allowed function that no longer inserts is a stale entry: the
	// list names where the inserts are, not where they might be.
	for _, where := range sortedKeys(allow) {
		if !seenAllowed[where] {
			return 0, fmt.Errorf("%s is allowed to insert but inserts none of the entities", where)
		}
	}
	lines := sortedKeys(found)
	for _, line := range lines {
		report(line)
	}
	return len(lines), nil
}

// inserted names the entity an inserter call writes, or is empty: the row's
// type, a Model of the entity up the chain, or a Table up the chain that
// names the entity's table (GORM's default name, as the store's entities
// have). A row whose static type is an interface is not attributed to any
// entity: the store's generic writers (pushed_state.go) insert platform rows
// that way, and the budget's intent lists the form as one it cannot see.
func (q *queryScan) inserted(call *ast.CallExpr) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !gormInserters[sel.Sel.Name] || !q.isGormMethod(sel) {
		return ""
	}
	if len(call.Args) > 0 {
		if e := q.entityOf(call.Args[0]); e != "" {
			return e
		}
	}
	if e := q.modelInChain(sel.X, map[types.Object]bool{}); e != "" {
		return e
	}
	return q.tableInChain(sel.X)
}

// tableInChain names the entity whose table a Table call in the chain that
// builds e names as a constant ("deployments", "deployments AS d").
func (q *queryScan) tableInChain(e ast.Expr) string {
	found := ""
	q.walkChain(e, map[types.Object]bool{}, func(call *ast.CallExpr, name string) {
		if name != "Table" || len(call.Args) == 0 {
			return
		}
		tv, ok := q.pkg.TypesInfo.Types[call.Args[0]]
		if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
			return
		}
		table := strings.Trim(strings.Fields(constant.StringVal(tv.Value) + " ")[0], "`\"[]")
		for entity := range q.entities {
			if strings.EqualFold(table, entityTable(entity)) {
				found = entity
			}
		}
	})
	return found
}

// entityTable is GORM's default table name of an entity type: snake case,
// plural.
func entityTable(name string) string {
	return schema.NamingStrategy{}.TableName(name)
}
