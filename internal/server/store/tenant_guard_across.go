//go:build tenantguard

package store

import (
	"regexp"
	"strings"
)

// The cross-tenant handle's raw SQL (ADR 0099, implementation step 3). Its
// call sites are listed by function in scripts/arch-constraints.md, so its
// raw SQL may read and delete the rows of every tenant. It never writes one
// in raw SQL: a row is inserted by the handle of its tenant (ADR 0094
// decision 5), and an update of a tenant-owned or child row goes through
// GORM, where the check refuses one that moves the row to another tenant or
// parent (movesRows; ADR 0099 decision 2). Finding the target of a raw
// write is the check's whole job here, so it refuses the forms that could
// hide it rather than parse them: a comment, in raw SQL that names a
// guarded table.

// acrossRawReason names raw SQL of the cross-tenant handle that it may not
// issue, or is empty: SQL naming a tenant-owned or child table with a
// comment in it, and an INSERT, REPLACE or UPDATE whose target is one,
// however its name is written (with a schema, in any quotes, right after
// the keyword).
func (g *guardTables) acrossRawReason(sql string) string {
	// Whether it names one is read from the text as written: a quote in a
	// comment would blank the rest of it in the masked form.
	if !g.anyName.MatchString(sql) {
		return ""
	}
	if sqlComment.MatchString(sql) {
		return "raw SQL from the cross-tenant handle naming a tenant-owned or tenant child table with a comment: " + sql
	}
	masked := maskSQL(singleQuotedNames(sql))
	for _, m := range rawWriteTarget.FindAllStringSubmatchIndex(masked, -1) {
		if table := masked[m[2]:m[3]]; g.guards(table) {
			return "a raw write of " + table + " from the cross-tenant handle, which only reads and deletes in raw SQL: " + sql
		}
	}
	return ""
}

// rawWriteTarget finds, in maskSQL's SQL, the table an INSERT or REPLACE
// writes (after INTO) or an UPDATE does (after UPDATE and its conflict
// clause), as group 1: with or without a schema, quoted in any way or not,
// with or without space between the keyword and a quote. ON CONFLICT ...
// DO UPDATE SET names no table there.
var rawWriteTarget = regexp.MustCompile("\\b(?:into|update(?:\\s*or\\s+[a-z]+)?)(?:\\s+|[`\"\\[])" + rawSchemaPrefix + "[`\"\\[]?([a-z0-9_]+)")

// singleQuotedNames writes a single-quoted word as a double-quoted name:
// SQLite reads 'deployments' after INTO or UPDATE as the name, and maskSQL
// would blank it as a string. A word in single quotes elsewhere (a value)
// becomes a name the patterns do not look for there.
func singleQuotedNames(sql string) string {
	b := []byte(sql)
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"', '`', '[':
			closing := b[i]
			if closing == '[' {
				closing = ']'
			}
			j := strings.IndexByte(sql[i+1:], closing)
			if j < 0 {
				return string(b)
			}
			i += j + 1
		case '\'':
			end, escaped := i+1, false
			for end < len(b) {
				if b[end] != '\'' {
					end++
					continue
				}
				if end+1 < len(b) && b[end+1] == '\'' {
					end, escaped = end+2, true // '' is a quote inside the string
					continue
				}
				break
			}
			if end >= len(b) {
				return string(b)
			}
			if !escaped && isPlainName(b[i+1:end]) {
				b[i], b[end] = '"', '"'
			}
			i = end
		}
	}
	return string(b)
}

func isPlainName(word []byte) bool {
	if len(word) == 0 {
		return false
	}
	for _, c := range word {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}
