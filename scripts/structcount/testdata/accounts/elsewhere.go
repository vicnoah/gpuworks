package accounts

// Elsewhere is an account entity in another file of the package.
type Elsewhere struct {
	ID   uint   `gorm:"primaryKey"`
	Slug string `gorm:"uniqueIndex"`
	Raw  []byte `gorm:"uniqueIndex"`
}

// notAStruct is refused.
type notAStruct int
