package main

import (
	"fmt"
	"go/ast"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gorm.io/gorm/schema"
)

// uniqueKeys counts, over the struct types named in typs (comma separated),
// the text columns that some unique key holds without the tenant, for the
// budget store_global_unique_account_keys (ADR 0094 decision 9.2). Tags are
// read as GORM v1.31 reads them (schema/utils.go ParseTagSetting, field.go,
// index.go, schema.go, migrator.go), and names come from GORM's own default
// NamingStrategy:
//
//   - a field tagged "-" or "-:all" is not a column; "-:migration" still is,
//     and GORM still builds its indexes
//   - a unique key is the primary key (primaryKey or primary_key fields, a
//     type: with PRIMARY KEY, or else the ID field), a true unique (any value
//     but empty or "false"), a type: with UNIQUE, or a named index that any
//     of its fields marks unique (uniqueIndex, unique or class:UNIQUE in the
//     options), the index holding every field that names it, as GORM merges
//     indexes by name; an unnamed index gets the name GORM gives it,
//     naming.IndexName(table, field or composite), and so merges with an
//     explicit index of that name
//   - raw DDL on the types' tables (uniqueDDL) adds keys over the same
//     columns, so a key written as a tag and as DDL is one key
//   - a key is held with the tenant when one of its columns is tenant_id
//   - only text columns count: string, []byte, byte arrays, sql.NullString,
//     and named types or aliases of the package that resolve to one of them
//   - a column counts once however many keys hold it; each name of a
//     multi-name field counts; the fields of an embedded struct of the
//     package (anonymous, named with embedded, or by pointer) are the type's
//     own, with embeddedPrefix applied to their column names
//   - what it cannot read it refuses rather than skips: a unique key on a
//     column whose type cannot be classified, an embedded struct of another
//     package, a measured type whose TableName is not a string constant
//     (other types' TableName is read only to find the next case), another
//     exported type whose TableName is one of the measured tables (its keys
//     are on the same table, so it must be measured too; unexported types
//     are the frozen shapes migrations use), a DDL key on a column the type
//     does not have, and an exemption that names no column or a column no
//     unique key holds
//
// exempt lists Type.Field pairs that are randomly generated credentials.
func uniqueKeys(files []*ast.File, typs string, exempt map[string]bool) (int, error) {
	types := localTypes(files)
	consts := stringConsts(files)
	names := tableNames(files, consts)
	ddl := uniqueDDL(files, consts)
	used := map[string]bool{}
	n := 0
	measured := splitList(typs)
	if err := sameTableElsewhere(measured, names); err != nil {
		return 0, err
	}
	for _, typ := range measured {
		spec, ok := types[typ]
		if !ok {
			return 0, fmt.Errorf("type %s not found", typ)
		}
		st, ok := spec.Type.(*ast.StructType)
		if !ok {
			return 0, fmt.Errorf("%s is not a struct", typ)
		}
		name, declared := names[typ]
		if declared && name == "" {
			return 0, fmt.Errorf("%s.TableName does not return a string constant", typ)
		}
		if !declared {
			name = naming.TableName(typ)
		}
		t := &table{name: name, indexes: map[string]*index{}}
		if err := t.collect(st, types, "", map[string]bool{typ: true}); err != nil {
			return 0, fmt.Errorf("%s: %w", typ, err)
		}
		t.primaryKey()
		if err := t.addDDL(ddl); err != nil {
			return 0, fmt.Errorf("%s: %w", typ, err)
		}
		count, err := t.globalTextColumns(typ, exempt, used)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", typ, err)
		}
		n += count
	}
	for pair := range exempt {
		if !used[pair] {
			return 0, fmt.Errorf("exemption %s names no column that a unique key holds", pair)
		}
	}
	return n, nil
}

var naming = schema.NamingStrategy{}

// sameTableElsewhere refuses an exported type outside measured whose
// TableName returns the table of a measured type: its tags declare keys on
// the same table, which the budget would otherwise miss.
func sameTableElsewhere(measured []string, names map[string]string) error {
	tables := map[string]string{}
	isMeasured := map[string]bool{}
	for _, typ := range measured {
		isMeasured[typ] = true
		name, declared := names[typ]
		if !declared {
			name = naming.TableName(typ)
		}
		if name != "" {
			tables[name] = typ
		}
	}
	others := make([]string, 0, len(names))
	for typ := range names {
		others = append(others, typ)
	}
	sort.Strings(others)
	for _, typ := range others {
		if isMeasured[typ] || !ast.IsExported(typ) {
			continue
		}
		if owner, ok := tables[names[typ]]; ok {
			return fmt.Errorf("%s.TableName is %q, the table of %s; measure %s too", typ, names[typ], owner, typ)
		}
	}
	return nil
}

type column struct {
	field   string
	db      string
	text    bool
	unknown bool
	primary bool
}

type index struct {
	unique bool
	cols   []string
}

type table struct {
	name    string
	cols    []*column
	byDB    map[string]*column
	indexes map[string]*index
	// keys are the unique keys found, each a set of column names.
	keys [][]string
}

// collect gathers the columns and indexes of st, descending into embedded
// structs of the package. path holds the types on the way down, so a type
// that embeds itself stops while a struct embedded twice is read twice.
func (t *table) collect(st *ast.StructType, types map[string]*ast.TypeSpec, prefix string, path map[string]bool) error {
	for _, f := range st.Fields.List {
		tag := gormTag(f)
		settings := tagSettings(tag)
		if v, ok := settings["-"]; ok {
			if v = strings.ToLower(strings.TrimSpace(v)); v == "-" || v == "all" {
				continue
			}
		}
		ft := f.Type
		if star, ok := ft.(*ast.StarExpr); ok {
			ft = star.X
		}
		if _, embedded := settings["EMBEDDED"]; len(f.Names) == 0 || embedded {
			switch e := ft.(type) {
			case *ast.Ident:
				spec, ok := types[e.Name]
				if !ok {
					return fmt.Errorf("embedded %s is not a type of the package", e.Name)
				}
				inner, ok := spec.Type.(*ast.StructType)
				if !ok {
					return fmt.Errorf("embedded %s is not a struct", e.Name)
				}
				if path[e.Name] {
					continue
				}
				down := map[string]bool{e.Name: true}
				for k := range path {
					down[k] = true
				}
				if err := t.collect(inner, types, prefix+settings["EMBEDDEDPREFIX"], down); err != nil {
					return err
				}
			case *ast.SelectorExpr:
				return fmt.Errorf("embedded %s.%s comes from another package and cannot be measured", e.X, e.Sel.Name)
			default:
				return fmt.Errorf("embedded field of an unsupported type")
			}
			continue
		}
		text, known := textType(f.Type, types, map[string]bool{})
		for _, name := range f.Names {
			db := settings["COLUMN"]
			if db == "" {
				db = naming.ColumnName("", name.Name)
			}
			c := &column{field: name.Name, db: strings.ToLower(prefix + db), text: text, unknown: !known}
			t.add(c)
			t.fieldKeys(c, name.Name, tag, settings)
		}
	}
	return nil
}

func (t *table) add(c *column) {
	if t.byDB == nil {
		t.byDB = map[string]*column{}
	}
	t.cols = append(t.cols, c)
	t.byDB[c.db] = c
}

var (
	uniqueWord  = regexp.MustCompile(`(?i)\bunique\b`)
	primaryWord = regexp.MustCompile(`(?i)\bprimary\s+key\b`)
)

// fieldKeys reads the keys one field declares: its own unique keys, whether
// it is a primary key, and the indexes it names, read from every segment of
// the raw tag as GORM's parseFieldIndexes reads them.
func (t *table) fieldKeys(c *column, field, tag string, settings map[string]string) {
	if truth(settings["PRIMARYKEY"]) || truth(settings["PRIMARY_KEY"]) || primaryWord.MatchString(settings["TYPE"]) {
		c.primary = true
	}
	if truth(settings["UNIQUE"]) || uniqueWord.MatchString(settings["TYPE"]) {
		t.keys = append(t.keys, []string{c.db})
	}
	for _, segment := range strings.Split(tag, ";") {
		key, value, _ := strings.Cut(segment, ":")
		k := strings.ToUpper(strings.TrimSpace(key))
		if k != "INDEX" && k != "UNIQUEINDEX" {
			continue
		}
		name, opts, _ := strings.Cut(value, ",")
		o := tagSettingsSep(opts, ",")
		if name == "" {
			// GORM names an unnamed index naming.IndexName(table, field or
			// composite), so it merges with an explicit index of that name.
			sub := field
			if composite, ok := o["COMPOSITE"]; ok && composite != "" && composite != "COMPOSITE" {
				sub = composite
			}
			name = naming.IndexName(t.name, sub)
		}
		idx := t.indexes[name]
		if idx == nil {
			idx = &index{}
			t.indexes[name] = idx
		}
		idx.cols = append(idx.cols, c.db)
		if k == "UNIQUEINDEX" || o["UNIQUE"] != "" || strings.EqualFold(o["CLASS"], "UNIQUE") {
			idx.unique = true
		}
	}
}

// primaryKey turns the primary fields, or the ID field when none is
// declared (GORM's schema.go), into one key, and the unique indexes into
// keys.
func (t *table) primaryKey() {
	var pk []string
	for _, c := range t.cols {
		if c.primary {
			pk = append(pk, c.db)
		}
	}
	if len(pk) == 0 {
		for _, c := range t.cols {
			if c.field == "ID" || c.db == "id" {
				pk = []string{c.db}
				break
			}
		}
	}
	if len(pk) > 0 {
		t.keys = append(t.keys, pk)
	}
	names := make([]string, 0, len(t.indexes))
	for name := range t.indexes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if idx := t.indexes[name]; idx.unique {
			t.keys = append(t.keys, idx.cols)
		}
	}
}

// addDDL adds the unique keys raw DDL declares on the table. A DDL column
// the type does not have is refused, unless the DDL gives its type.
func (t *table) addDDL(ddl []ddlKey) error {
	for _, k := range ddl {
		if !tableMatches(k.table, t.name) {
			continue
		}
		for _, col := range k.cols {
			if t.byDB[col] != nil {
				continue
			}
			sqlType, ok := k.types[col]
			if !ok {
				return fmt.Errorf("raw DDL declares a unique key on %s.%s, which the type has no column for", k.table, col)
			}
			t.add(&column{field: col, db: col, text: !integerType(sqlType)})
		}
		t.keys = append(t.keys, k.cols)
	}
	return nil
}

func (t *table) globalTextColumns(typ string, exempt, used map[string]bool) (int, error) {
	held := map[string]bool{}
	global := map[string]bool{}
	for _, key := range t.keys {
		scoped := false
		for _, col := range key {
			if col == "tenant_id" {
				scoped = true
			}
		}
		for _, col := range key {
			held[col] = true
			if !scoped {
				global[col] = true
			}
		}
	}
	n := 0
	for _, c := range t.cols {
		pair := typ + "." + c.field
		if exempt[pair] {
			if held[c.db] {
				used[pair] = true
			}
			continue
		}
		if !held[c.db] {
			continue
		}
		if c.unknown {
			return 0, fmt.Errorf("%s: a unique key on a column whose type cannot be classified", c.field)
		}
		if c.text && global[c.db] {
			n++
		}
	}
	return n, nil
}

// truth is GORM's utils.CheckTruth: set, and not empty or "false".
func truth(v string) bool { return v != "" && !strings.EqualFold(v, "false") }

// textType reports whether a column type is text, and whether it could be
// classified at all.
func textType(t ast.Expr, types map[string]*ast.TypeSpec, seen map[string]bool) (text, known bool) {
	switch t := t.(type) {
	case *ast.StarExpr:
		return textType(t.X, types, seen)
	case *ast.Ident:
		switch t.Name {
		case "string":
			return true, true
		case "bool", "byte", "rune", "int", "int8", "int16", "int32", "int64",
			"uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "float32", "float64":
			return false, true
		}
		spec, ok := types[t.Name]
		if !ok || seen[t.Name] {
			return false, false
		}
		if _, isStruct := spec.Type.(*ast.StructType); isStruct {
			return false, false
		}
		seen[t.Name] = true
		return textType(spec.Type, types, seen)
	case *ast.ArrayType:
		if id, ok := t.Elt.(*ast.Ident); ok && (id.Name == "byte" || id.Name == "uint8") {
			return true, true
		}
	case *ast.SelectorExpr:
		pkg, _ := t.X.(*ast.Ident)
		if pkg == nil {
			return false, false
		}
		switch pkg.Name + "." + t.Sel.Name {
		case "sql.NullString":
			return true, true
		case "sql.NullBool", "sql.NullByte", "sql.NullInt16", "sql.NullInt32", "sql.NullInt64",
			"sql.NullFloat64", "sql.NullTime", "time.Time", "time.Duration":
			return false, true
		}
	}
	return false, false
}

func gormTag(f *ast.Field) string {
	if f.Tag == nil {
		return ""
	}
	raw, err := strconv.Unquote(f.Tag.Value)
	if err != nil {
		return ""
	}
	return reflect.StructTag(raw).Get("gorm")
}

func tagSettings(tag string) map[string]string { return tagSettingsSep(tag, ";") }

// tagSettingsSep is GORM's schema.ParseTagSetting: upper-case keys, a key
// without a value maps to itself, and a backslash escapes the separator.
func tagSettingsSep(str, sep string) map[string]string {
	settings := map[string]string{}
	names := strings.Split(str, sep)
	for i := 0; i < len(names); i++ {
		s := names[i]
		for strings.HasSuffix(s, `\`) && i+1 < len(names) {
			i++
			s = s[:len(s)-1] + sep + names[i]
		}
		values := strings.Split(s, ":")
		k := strings.TrimSpace(strings.ToUpper(values[0]))
		switch {
		case len(values) >= 2:
			settings[k] = strings.ReplaceAll(strings.Join(values[1:], ":"), `\"`, `"`)
		case k != "":
			settings[k] = k
		}
	}
	return settings
}

func splitList(list string) []string {
	var out []string
	for _, item := range strings.Split(list, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	sort.Strings(out)
	return out
}
