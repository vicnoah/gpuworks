package accounts

// Ignore: "-" and "-:all" are not columns; "-:migration" still is (GORM
// still builds its indexes), and an unknown value does nothing.
type Ignore struct {
	ID        uint   `gorm:"primaryKey"`
	Gone      string `gorm:"-;uniqueIndex"`
	GoneAll   string `gorm:"-:all;uniqueIndex"`
	Migration string `gorm:"-:migration;uniqueIndex"`
	Unknown   string `gorm:"-:foo;uniqueIndex"`
}

// TypePrimary declares a primary key inside type:. GORM still also makes
// ID the primary key (SQLite then refuses the table), so Code is held by a
// key of its own either way.
type TypePrimary struct {
	ID   uint
	Code string `gorm:"type:text PRIMARY KEY"`
}

// Prefixed embeds Owned twice under different prefixes: the inner TenantID
// becomes owner_tenant_id and buyer_tenant_id, which are not the tenant.
type Prefixed struct {
	ID    uint  `gorm:"primaryKey"`
	Owner Owned `gorm:"embedded;embeddedPrefix:owner_"`
	Buyer Owned `gorm:"embedded;embeddedPrefix:buyer_"`
}

type Owned struct {
	TenantID uint   `gorm:"uniqueIndex:idx_owned,priority:1"`
	Handle   string `gorm:"uniqueIndex:idx_owned,priority:2"`
}

// Merged: GORM merges indexes by name, so a plain index on TenantID and a
// unique index of the same name on Nick are one unique key with the tenant,
// and composite: names a shared index the same way.
type Merged struct {
	ID       uint   `gorm:"primaryKey"`
	TenantID uint   `gorm:"index:idx_t;uniqueIndex:,composite:tn"`
	Nick     string `gorm:"uniqueIndex:idx_t"`
	Mail     string `gorm:"uniqueIndex:,composite:tn"`
}

// Units counts raw DDL per column, like tags: a two-column text index is
// two columns, an integer column is none, and DDL repeating a tag index is
// the same column.
type Units struct {
	ID     uint   `gorm:"primaryKey"`
	Nick   string `gorm:"uniqueIndex:idx_units_nick"`
	Mail   string
	Phone  string
	RoleID uint
}

func (Units) TableName() string { return "units" }

const unitsPair = "CREATE UNIQUE INDEX idx_units_contact ON units(mail, phone)"

const unitsRole = "CREATE UNIQUE INDEX idx_units_role ON units(role_id)"

const unitsCopy = "CREATE UNIQUE INDEX idx_units_nick ON units(nick)"

// Joined's keys are built by compile-time concatenation and with a schema
// prefix.
type Joined struct {
	ID   uint `gorm:"primaryKey"`
	Slug string
	Code string
}

func (Joined) TableName() string { return "joined" }

const joinedPrefix = "CREATE UNIQUE INDEX idx_joined_slug "

var joinedSlug = joinedPrefix + "ON joined(slug)"

const joinedCode = "CREATE UNIQUE INDEX idx_joined_code ON main.joined(code)"

// Unnamed indexes get GORM's name for them, idx_<table>_<field>, so they
// merge with an explicit index of that name. UnnamedMerge: Email's plain
// index becomes part of the unique idx_unnamed_merges_email.
type UnnamedMerge struct {
	ID    uint   `gorm:"primaryKey"`
	Email string `gorm:"index"`
	Other int    `gorm:"uniqueIndex:idx_unnamed_merges_email"`
}

// UnnamedTenant: Nick's unique index takes in TenantID's index of the same
// name, which holds it with the tenant.
type UnnamedTenant struct {
	ID       uint   `gorm:"primaryKey"`
	Nick     string `gorm:"uniqueIndex"`
	TenantID uint   `gorm:"index:idx_unnamed_tenants_nick"`
}

// Gadget's TableName returns a + of a constant and a literal; Widget's
// returns something no constant evaluation reads, which only matters if
// Widget is measured.
const widgetsTable = "widgets"

type Widget struct {
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"uniqueIndex"`
}

func (Widget) TableName() string { return tableFor("widget") }

func tableFor(s string) string { return s + "s" }

type Gadget struct {
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"uniqueIndex"`
}

func (Gadget) TableName() string { return widgetsTable + "_gadgets" }
