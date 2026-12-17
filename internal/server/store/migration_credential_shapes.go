package store

import "time"

// The credential tables as migrations 137, 140 and 253 create them, before
// migration 310 gives them their tenant. Those migrations once used the live
// entities, which now carry tenant_id with no default (ADR 0094 decision 6):
// run with them, the migrations would create the tables with tenant_id
// before 310, or fail to add the column to a table that already has rows,
// as SQLite refuses a NOT NULL column without a default there. Frozen here,
// a new database and an upgraded one reach migration 310 in the same shape
// and leave it with the same schema (decision 6: history uses frozen
// shapes).

// platformTokensV137 is platform_tokens as migration 137 creates it.
type platformTokensV137 struct {
	ID         uint   `gorm:"primaryKey"`
	UserID     uint   `gorm:"index"`
	Name       string `gorm:"size:128"`
	Prefix     string `gorm:"size:16"`
	Hash       string `gorm:"uniqueIndex;size:64"`
	Scope      string `gorm:"size:8"`
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
	CreatedAt  time.Time
}

func (platformTokensV137) TableName() string { return "platform_tokens" }

// managementSessionsV140 is management_sessions as migration 140 creates it.
type managementSessionsV140 struct {
	TokenHash         string `gorm:"primaryKey;size:64"`
	UserID            uint   `gorm:"index"`
	CreatedAt         time.Time
	ExpiresAt         time.Time `gorm:"index"`
	AbsoluteExpiresAt time.Time `gorm:"index"`
}

func (managementSessionsV140) TableName() string { return "management_sessions" }

// signInTicketsV253 is sign_in_tickets as migration 253 creates it.
type signInTicketsV253 struct {
	TokenHash  string    `gorm:"primaryKey;size:64"`
	UserID     uint      `gorm:"not null"`
	IdentityID uint      `gorm:"not null"`
	Source     string    `gorm:"size:32;not null"`
	Handle     string    `gorm:"size:64;not null"`
	ExpiresAt  time.Time `gorm:"not null;index"`
}

func (signInTicketsV253) TableName() string { return "sign_in_tickets" }
