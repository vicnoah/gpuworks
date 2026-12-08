package main

import (
	"go/ast"
	"go/token"
	"regexp"
	"strconv"
	"strings"
)

// ddlKey is one unique key raw DDL declares: a CREATE UNIQUE INDEX, or in a
// CREATE TABLE a UNIQUE constraint, a column-level UNIQUE, or the primary
// key. types holds the SQL types a CREATE TABLE gives its columns.
type ddlKey struct {
	table string
	cols  []string
	types map[string]string
}

// uniqueDDL reads the unique keys raw SQL declares in the package's string
// constants: literals, constants, and compile-time concatenations of them
// with +, unquoted first (so ON \"users\" in a Go string is seen). Statements
// are matched without regard to case, across lines, with or without a
// schema prefix (main.users). SQL built at run time (fmt.Sprintf, strings
// joined in loops) is not read.
func uniqueDDL(files []*ast.File, consts map[string]string) []ddlKey {
	var out []ddlKey
	for _, f := range files {
		ast.Inspect(f, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.BinaryExpr:
				if s, ok := foldString(n, consts); ok {
					out = append(out, parseDDL(s)...)
					return false
				}
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					if s, err := strconv.Unquote(n.Value); err == nil {
						out = append(out, parseDDL(s)...)
					}
				}
			}
			return true
		})
	}
	return out
}

// stringConsts maps the package's string constants to their values.
func stringConsts(files []*ast.File) map[string]string {
	raw := map[string]ast.Expr{}
	for _, f := range files {
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, s := range g.Specs {
				vs := s.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						raw[name.Name] = vs.Values[i]
					}
				}
			}
		}
	}
	out := map[string]string{}
	for name, expr := range raw {
		if s, ok := foldString(expr, nil); ok {
			out[name] = s
		}
	}
	// One more pass resolves constants defined from other constants.
	for name, expr := range raw {
		if s, ok := foldString(expr, out); ok {
			out[name] = s
		}
	}
	return out
}

// foldString evaluates a constant string expression: literals, known
// constants and + between them.
func foldString(e ast.Expr, consts map[string]string) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.Ident:
		s, ok := consts[e.Name]
		return s, ok
	case *ast.ParenExpr:
		return foldString(e.X, consts)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		x, ok := foldString(e.X, consts)
		if !ok {
			return "", false
		}
		y, ok := foldString(e.Y, consts)
		return x + y, ok
	}
	return "", false
}

// tableNames maps each type with a TableName method to the string constant
// it returns: a literal, a package constant, or a + of them. A TableName it
// cannot evaluate maps to "", which uniqueKeys refuses only for the types it
// measures.
func tableNames(files []*ast.File, consts map[string]string) map[string]string {
	out := map[string]string{}
	for _, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "TableName" || fn.Recv == nil || len(fn.Recv.List) == 0 {
				continue
			}
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			id, ok := recv.(*ast.Ident)
			if !ok {
				continue
			}
			name := ""
			if fn.Body != nil && len(fn.Body.List) == 1 {
				if ret, ok := fn.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
					name, _ = foldString(ret.Results[0], consts)
				}
			}
			out[id.Name] = name
		}
	}
	return out
}

const ident = "(?:[`\"\\[]?\\w+[`\"\\]]?\\.)?[`\"\\[]?(\\w+)[`\"\\]]?"

var (
	uniqueIndexStmt = regexp.MustCompile(`(?is)\bcreate\s+unique\s+index\s+(?:if\s+not\s+exists\s+)?\S+\s+on\s+` + ident + `\s*\(([^)]*)\)`)
	createTableHead = regexp.MustCompile(`(?is)\bcreate\s+table\s+(?:if\s+not\s+exists\s+)?` + ident + `\s*\(`)
	uniqueClause    = regexp.MustCompile(`(?is)^(?:constraint\s+\S+\s+)?unique\s*\(([^)]*)\)`)
	primaryClause   = regexp.MustCompile(`(?is)^(?:constraint\s+\S+\s+)?primary\s+key\s*\(([^)]*)\)`)
	columnDef       = regexp.MustCompile(`(?is)^` + "[`\"\\[]?(\\w+)[`\"\\]]?" + `\s+(\w+)`)
)

func parseDDL(sql string) []ddlKey {
	var out []ddlKey
	for _, m := range uniqueIndexStmt.FindAllStringSubmatch(sql, -1) {
		out = append(out, ddlKey{table: strings.ToLower(m[1]), cols: columnList(m[2])})
	}
	for _, loc := range createTableHead.FindAllStringSubmatchIndex(sql, -1) {
		name := strings.ToLower(sql[loc[2]:loc[3]])
		body, ok := balanced(sql[loc[1]:])
		if !ok {
			continue
		}
		items := splitTopLevel(body)
		types := map[string]string{}
		for _, item := range items {
			if m := columnDef.FindStringSubmatch(item); m != nil && !isClause(item) {
				types[strings.ToLower(m[1])] = m[2]
			}
		}
		for _, item := range items {
			switch {
			case uniqueClause.MatchString(item):
				out = append(out, ddlKey{table: name, cols: columnList(uniqueClause.FindStringSubmatch(item)[1]), types: types})
			case primaryClause.MatchString(item):
				out = append(out, ddlKey{table: name, cols: columnList(primaryClause.FindStringSubmatch(item)[1]), types: types})
			case isClause(item):
			default:
				m := columnDef.FindStringSubmatch(item)
				if m == nil {
					continue
				}
				if uniqueWord.MatchString(item) || primaryWord.MatchString(item) {
					out = append(out, ddlKey{table: name, cols: []string{strings.ToLower(m[1])}, types: types})
				}
			}
		}
	}
	return out
}

// tableMatches reports whether a DDL table name is the table, or the table
// followed by _ and a suffix, the temporary name a rebuild uses.
func tableMatches(ddlTable, table string) bool {
	return ddlTable == table || strings.HasPrefix(ddlTable, table+"_")
}

func columnList(cols string) []string {
	var out []string
	for _, c := range strings.Split(cols, ",") {
		c = strings.Fields(strings.TrimSpace(c) + " ")[0] // drop ASC/DESC/COLLATE
		out = append(out, strings.ToLower(strings.Trim(c, "`\"[]")))
	}
	return out
}

func isClause(item string) bool {
	switch strings.ToLower(strings.Fields(item + " x")[0]) {
	case "constraint", "unique", "primary", "foreign", "check":
		return true
	}
	return false
}

func integerType(t string) bool { return strings.Contains(strings.ToLower(t), "int") }

// balanced returns the text up to the parenthesis that closes one already
// opened.
func balanced(s string) (string, bool) {
	depth := 1
	for i, c := range s {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return s[:i], true
			}
		}
	}
	return "", false
}

// splitTopLevel splits a CREATE TABLE body at the commas outside
// parentheses.
func splitTopLevel(body string) []string {
	var out []string
	depth, start := 0, 0
	for i, c := range body {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(body[start:i]))
				start = i + 1
			}
		}
	}
	return append(out, strings.TrimSpace(body[start:]))
}
