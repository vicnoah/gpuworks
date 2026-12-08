package store

import (
	"time"

	"gorm.io/gorm"
)

// The account tables as the migrations before 257 create them. Those
// migrations once used the live entities, which now carry tenant_id with no
// default (ADR 0094 decision 6); SQLite refuses to add such a column to a
// table that has rows, so a database upgraded from before 257 could not get
// past them. Frozen here, a new database and an upgraded one reach migration
// 257 in the same shape and leave it with the same schema.

// usersBaseline is users as the baseline migration creates it. local_admin
// comes from migration 225, disabled_at from 252, tenant_id from 257 and the
// lock columns from 261.
type usersBaseline struct {
	ID           uint   `gorm:"primaryKey"`
	Username     string `gorm:"uniqueIndex;size:64"`
	PasswordHash string `gorm:"size:256"`
	Role         string `gorm:"size:16"`
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (usersBaseline) TableName() string { return "users" }

// usersV257 is users as migration 257 rebuilds it: with its tenant, before
// migration 261 adds the lock. 257 creates the table from this frozen shape,
// not from the live entity, so a new database and one upgraded from a
// release that ran 257 both reach 261 in the same shape and leave it with
// the same schema (ADR 0100 decision 2).
type usersV257 struct {
	ID           uint     `gorm:"primaryKey"`
	TenantID     TenantID `gorm:"not null;check:tenant_id > 0;index:idx_users_tenant;uniqueIndex:idx_users_tenant_username,priority:1"`
	Username     string   `gorm:"size:64;uniqueIndex:idx_users_tenant_username,priority:2"`
	PasswordHash string   `gorm:"size:256"`
	Role         string   `gorm:"size:16"`
	LocalAdmin   bool     `gorm:"not null;default:false;check:chk_users_local_admin_tenant,local_admin = 0 OR tenant_id = 1"`
	DisabledAt   *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (usersV257) TableName() string { return "users" }

// userIdentitiesV252 is user_identities as migration 252 creates it; 253 adds
// the per-source index and 257 the tenant.
type userIdentitiesV252 struct {
	ID           uint   `gorm:"primaryKey"`
	UserID       uint   `gorm:"index;not null"`
	Source       string `gorm:"size:32;not null;uniqueIndex:idx_user_identities_source_subject,priority:1"`
	Subject      string `gorm:"size:256;not null;uniqueIndex:idx_user_identities_source_subject,priority:2"`
	CreatedAt    time.Time
	LastSignInAt *time.Time
}

func (userIdentitiesV252) TableName() string { return "user_identities" }

// addIdentitySourceIndex is the index migration 253 adds: one source's links
// in id order. Migration 257 replaces it with one that leads with the tenant.
func addIdentitySourceIndex(db *gorm.DB) error {
	return db.Exec("CREATE INDEX IF NOT EXISTS `" + legacyIdentitySourceIndex + "` ON `user_identities`(`source`)").Error
}
