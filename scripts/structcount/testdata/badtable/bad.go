// Package badtable has a TableName that is not a string constant, which the
// uniquekeys measure cannot resolve and refuses.
package badtable

var name = "accounts"

type Account struct {
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"uniqueIndex"`
}

func (Account) TableName() string { return name }
