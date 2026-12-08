package accounts

import (
	"database/sql"

	"example.com/other"
)

// Handle and Text resolve to string, so a unique key on them is a text key.
type Handle string

type Text = string

// More holds the spellings GORM accepts that a narrower reading missed: a
// named string type, an alias, sql.NullString, the old primary_key, a
// unique with any true value, UNIQUE inside type:, a pointer to string, a
// named embedded struct and an embedded pointer.
type More struct {
	ByHandle   Handle         `gorm:"uniqueIndex"`
	ByAlias    Text           `gorm:"uniqueIndex"`
	ByNull     sql.NullString `gorm:"uniqueIndex"`
	OldPrimary string         `gorm:"primary_key"`
	UniqueOne  string         `gorm:"unique:1"`
	TypeUnique string         `gorm:"type:varchar(64) UNIQUE"`
	ByPointer  *string        `gorm:"uniqueIndex"`
	Extra      Named          `gorm:"embedded"`
	*Pointed
}

type Named struct {
	Nick string `gorm:"uniqueIndex"`
}

type Pointed struct {
	Tag string `gorm:"uniqueIndex"`
}

// ImplicitID has no declared primary key, so GORM makes ID the primary key,
// and here ID is text.
type ImplicitID struct {
	ID   string
	Name string
}

// TenantColumn: the tenant is the column tenant_id, whatever the field is
// called; a TenantID field GORM ignores does not hold a key with the tenant.
type TenantColumn struct {
	ID       uint   `gorm:"primaryKey"`
	Tenant   uint   `gorm:"column:tenant_id;uniqueIndex:idx_code,priority:1"`
	Code     string `gorm:"uniqueIndex:idx_code,priority:2"`
	TenantID uint   `gorm:"-:all;uniqueIndex:idx_other"`
	Other    string `gorm:"uniqueIndex:idx_other"`
}

// Foreign embeds a struct of another package, which cannot be read.
type Foreign struct {
	other.Base
}

// Opaque has a unique key on a column of a type that cannot be classified.
type Opaque struct {
	ID   uint              `gorm:"primaryKey"`
	Data map[string]string `gorm:"uniqueIndex"`
}

// Ledger's table is ledgers; the raw DDL below declares unique keys on it,
// each column through one form only.
type Ledger struct {
	ID       uint
	Name     string
	Code     string
	Ref      string
	Slug     string
	TenantID uint
}

// name: lower case.
const ledgerDDL = "create unique index idx_ledger_name on ledgers(name)"

// code: across lines, the table name quoted.
const ledgerSplit = `CREATE UNIQUE INDEX idx_ledger_code
	ON "ledgers" (code)`

// ref: the quotes escaped in a Go string.
const ledgerQuoted = "CREATE UNIQUE INDEX idx_ledger_ref ON \"ledgers\" (ref)"

// slug with the tenant does not count.
const ledgerScoped = "CREATE UNIQUE INDEX idx_ledger_slug ON \"ledgers\" (tenant_id, slug)"

// A rebuild's temporary table: slug through a table UNIQUE, legacy_code
// through a column UNIQUE on a column only the DDL has, typed by its SQL
// type; not the integer primary key or the integer legacy_no.
const ledgerRebuild = `CREATE TABLE ledgers_new (
	id INTEGER PRIMARY KEY,
	name TEXT,
	slug TEXT,
	tenant_id INTEGER,
	legacy_no INTEGER UNIQUE,
	legacy_code TEXT UNIQUE,
	UNIQUE (tenant_id, slug),
	UNIQUE (slug)
)`

// serial: a table-level primary key.
const ledgerOld = `CREATE TABLE ledgers_old (
	id INTEGER,
	serial TEXT,
	PRIMARY KEY (serial)
)`

// Other tables do not count.
const otherTables = "CREATE TABLE ledgers2 (key TEXT PRIMARY KEY); CREATE TABLE other (x TEXT UNIQUE)"
