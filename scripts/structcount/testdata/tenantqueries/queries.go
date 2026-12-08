// Package tenantqueries is the fixture of the tenantqueries measure: every
// form of a read, update or delete of a tenant-owned entity, scoped by a
// helper or not. Each statement the measure must count is marked "counted".
package tenantqueries

import "gorm.io/gorm"

type User struct {
	ID       uint
	TenantID uint
	Username string
}

type UserIdentity struct {
	ID     uint
	UserID uint
}

type Node struct{ ID uint }

type TenantStore struct {
	db *gorm.DB
	id uint
}

type holder struct{ user User }

func (t *TenantStore) users(db *gorm.DB) *gorm.DB {
	return db.Model(&User{}).Where("tenant_id = ?", t.id)
}

func credentialOwners(db *gorm.DB) *gorm.DB { return db.Model(&User{}).Where("tenant_id = 1") }

func scopedForms(t *TenantStore, tx *gorm.DB) {
	var u User
	var users []User
	var h holder
	var n int64
	t.users(tx).First(&u, 1)
	t.users(t.db).Where("username = ?", "a").Find(&users)
	credentialOwners(tx).First(&h.user, 1)
	t.users(tx).Where("id = ?", 1).Update("username", "b")
	t.users(tx).Count(&n)
	q := t.users(tx).Where("id > ?", 0)
	q = q.Order("id")
	q.Find(&users)
	tx.Create(&User{TenantID: 1}) // an insert: the tenant is on the row
	tx.Find(&[]Node{})            // not a tenant-owned entity
}

func unscopedForms(t *TenantStore, tx *gorm.DB) {
	var u User
	var users []User
	var link UserIdentity
	var h holder
	var n int64
	tx.First(&u, 1)                            // counted
	tx.Where("username = ?", "a").Find(&users) // counted
	t.db.First(&h.user, 1)                     // counted
	tx.Model(&u).Update("username", "b")       // counted
	tx.Model(&UserIdentity{}).Count(&n)        // counted
	tx.Where("id = ?", 1).Delete(&link)        // counted
	tx.Save(&u)                                // counted
	q := t.users(tx)
	q = tx.Where("id > ?", 0) // one value assigned to q is not scoped
	q.Find(&users)            // counted
	m := tx.Model(&User{})
	m.Where("id = ?", 1).Update("username", "c") // counted
}

func variableForms(t *TenantStore, tx *gorm.DB) {
	var u User
	var scoped *gorm.DB
	scoped = t.users(tx)
	scoped.First(&u, 1)
	tx = tx.Where("id = ?", 1) // a parameter starts unscoped
	tx.First(&u)               // counted
	_ = func(db *gorm.DB) error {
		return db.First(&u, 1).Error // counted
	}
}
