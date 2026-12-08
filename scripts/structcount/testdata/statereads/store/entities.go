package store

import "time"

// User declares the fields; a declaration is not a read, nor is a comment
// that names u.DisabledAt or disabled_at.
type User struct {
	DisabledAt  *time.Time
	LockedAt    *time.Time
	LockedUntil *time.Time
	LockReason  *string `gorm:"size:16"`
}
