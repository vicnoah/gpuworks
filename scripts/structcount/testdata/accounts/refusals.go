package accounts

// Phantom's DDL puts a unique key on ghost, a column the type does not have
// and the DDL gives no type for: refused.
type Phantom struct {
	ID uint `gorm:"primaryKey"`
}

func (Phantom) TableName() string { return "phantoms" }

const phantomDDL = "CREATE UNIQUE INDEX idx_phantoms_ghost ON phantoms(ghost)"

// Builtin embeds error, an identifier that is no type of the package:
// refused.
type Builtin struct {
	error
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"unique"`
}

// Loop embeds itself through a pointer; the walk stops there and counts
// Name once.
type Loop struct {
	*Loop
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"unique"`
}

// Chain's table name is a constant defined from another constant, read
// only on the second pass over the constants; its DDL names that table.
const chainBase = "chain"

const chainTable = chainBase + "s"

type Chain struct {
	ID   uint `gorm:"primaryKey"`
	Code string
}

func (Chain) TableName() string { return chainTable }

const chainDDL = "CREATE UNIQUE INDEX idx_chains_code ON chains(code)"

// Twin and TwinView map to the same table, so measuring Twin alone is
// refused; twinFrozen, unexported like a migration's frozen shape, maps to
// it too and is not.
type Twin struct {
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"unique"`
}

func (Twin) TableName() string { return "twins" }

type TwinView struct {
	Name  string `gorm:"primaryKey"`
	Alias string `gorm:"uniqueIndex"`
}

func (TwinView) TableName() string { return "twins" }

type twinFrozen struct {
	Handle string `gorm:"uniqueIndex"`
}

func (twinFrozen) TableName() string { return "twins" }
