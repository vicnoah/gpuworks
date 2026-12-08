package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// stateReads counts, over every non-test Go file under the comma-separated
// roots, the places that read an account's or a tenant's state outside the
// one function that decides what a state refuses (ADR 0100 decision 7):
// selectors of a field named in fields (u.DisabledAt, owner.LockReason),
// keys naming such a field in a composite literal of one of the entities,
// named with their package (store.User: a condition written as
// User{LockedAt: ...} inside package store, or &store.User{...} outside
// it), and string
// literals that name a column in columns or a field in fields as a whole
// word (SQL text, the arguments of Select, Where and Update, which GORM
// takes in either spelling), since a query that reads only the column never
// goes through the field. Struct tags are not reads (a DTO's
// json name), nor are comments or the keys of other types' literals (a
// DTO built from the state); generated files, testdata directories and the
// files whose slash path, as the roots name it, matches skip are not read.
// It prints each finding on stderr when verbose is set.
func stateReads(roots string, fields, columns, entities map[string]bool, skip *regexp.Regexp, report func(string)) (int, error) {
	if len(fields) == 0 || len(columns) == 0 || len(entities) == 0 {
		return 0, fmt.Errorf("statereads needs -fields, -columns and -type")
	}
	// GORM takes a field's Go name wherever it takes a column's, so both
	// spellings count in a string.
	names := make([]string, 0, len(columns)+len(fields))
	for c := range columns {
		names = append(names, regexp.QuoteMeta(c))
	}
	for f := range fields {
		names = append(names, regexp.QuoteMeta(f))
	}
	sort.Strings(names)
	r := stateReader{
		fset:     token.NewFileSet(),
		fields:   fields,
		entities: entities,
		column:   regexp.MustCompile(`\b(` + strings.Join(names, "|") + `)\b`),
		skip:     skip,
	}
	for _, root := range strings.Split(roots, ",") {
		if err := r.walk(strings.TrimSpace(root)); err != nil {
			return 0, err
		}
	}
	if r.files == 0 {
		return 0, fmt.Errorf("no Go files under %s", roots)
	}
	for _, line := range r.findings {
		report(line)
	}
	return len(r.findings), nil
}

type stateReader struct {
	fset             *token.FileSet
	fields, entities map[string]bool
	column, skip     *regexp.Regexp
	files            int
	findings         []string
}

func (r *stateReader) walk(root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if r.skip != nil && r.skip.MatchString(filepath.ToSlash(path)) {
			return nil
		}
		f, err := parser.ParseFile(r.fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if ast.IsGenerated(f) {
			return nil
		}
		r.files++
		r.file(f)
		return nil
	})
}

func (r *stateReader) file(f *ast.File) {
	tags := map[*ast.BasicLit]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if field, ok := n.(*ast.Field); ok && field.Tag != nil {
			tags[field.Tag] = true
		}
		return true
	})
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if r.fields[x.Sel.Name] {
				r.found(x.Sel.Pos(), "field "+x.Sel.Name)
			}
		case *ast.CompositeLit:
			name := qualifiedName(f.Name.Name, x.Type)
			if !r.entities[name] {
				return true
			}
			for _, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok && r.fields[key.Name] {
						r.found(key.Pos(), "field "+key.Name+" in a "+name+" literal")
					}
				}
			}
		case *ast.BasicLit:
			if x.Kind != token.STRING || tags[x] {
				return true
			}
			text, err := strconv.Unquote(x.Value)
			if err != nil {
				text = x.Value
			}
			if m := r.column.FindString(text); m != "" {
				r.found(x.Pos(), "name "+m)
			}
		}
		return true
	})
}

func (r *stateReader) found(pos token.Pos, what string) {
	r.findings = append(r.findings, fmt.Sprintf("%s: %s", r.fset.Position(pos), what))
}

// qualifiedName is the package-qualified name of a composite literal's
// type in a file of package pkg: store.User for User in package store and
// for store.User anywhere, through a pointer too; "" for any other type
// expression.
func qualifiedName(pkg string, t ast.Expr) string {
	switch x := t.(type) {
	case *ast.Ident:
		return pkg + "." + x.Name
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok {
			return p.Name + "." + x.Sel.Name
		}
	case *ast.StarExpr:
		return qualifiedName(pkg, x.X)
	}
	return ""
}
