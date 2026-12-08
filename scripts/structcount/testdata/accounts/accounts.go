// Package accounts is the fixture of the uniquekeys measure: every way a
// unique key can be written in a GORM tag, and the ones a line-matching
// count missed.
package accounts

// Spellings holds one global unique key per text column, in each form GORM
// accepts.
type Spellings struct {
	ID         uint   `gorm:"primaryKey"`
	A          string `gorm:"uniqueIndex"`
	B          string `gorm:"unique"`
	C          string `gorm:"unique:true"`
	D          string `gorm:"size:64;UNIQUEINDEX"`
	E          string `gorm:"UniqueIndex:idx_e"`
	F          string `gorm:"index:idx_f,unique"`
	G          string `gorm:"index:idx_g,class:UNIQUE"`
	H          string `gorm:"size:64; unique"`
	NotUnique  string `gorm:"index"`
	NotUnique2 string `gorm:"unique:false"`
}

// Scoping: a key is held with the tenant only when tenant_id is one of its
// columns, whatever the index is called.
type Scoping struct {
	ID       uint   `gorm:"primaryKey"`
	TenantID uint   `gorm:"not null;uniqueIndex:idx_scoping_tenant_name,priority:1;uniqueIndex:idx_pair,priority:1"`
	Name     string `gorm:"uniqueIndex:idx_scoping_tenant_name,priority:2"`
	// Both: one key with the tenant and one without counts the column once.
	Both string `gorm:"uniqueIndex:idx_pair,priority:2;uniqueIndex:idx_both_global"`
	// Misnamed has "tenant" in its index name but no tenant_id column.
	Misnamed string `gorm:"uniqueIndex:idx_scoping_tenant_misnamed"`
}

// Shapes: several names on one line, a key shared by two columns, a text
// primary key, integer keys, a field called Hash that is not exempt, and an
// embedded struct of the package.
type Shapes struct {
	Email, Phone string `gorm:"uniqueIndex"`
	Left         string `gorm:"uniqueIndex:idx_shared"`
	Right        string `gorm:"uniqueIndex:idx_shared"`
	Login        string `gorm:"primaryKey"`
	Counter      uint   `gorm:"uniqueIndex"`
	Hash         string `gorm:"uniqueIndex"`
	Token        string `gorm:"uniqueIndex"`
	Ignored      string `gorm:"-"`
	Embedded
}

// Embedded's columns are Shapes' own.
type Embedded struct {
	Nickname string `gorm:"uniqueIndex"`
}
