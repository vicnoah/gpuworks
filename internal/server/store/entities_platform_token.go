package store

import "time"

// Platform token scopes, by the effect of what a token may do (ADR 0133): a
// read token reads and previews, a recoverable token also makes changes a
// later request can put back, a write token does whatever its user may.
const (
	PlatformTokenRead        = "read"
	PlatformTokenRecoverable = "recoverable"
	PlatformTokenWrite       = "write"
)

// ValidPlatformTokenScope reports whether scope is one of the three.
func ValidPlatformTokenScope(scope string) bool {
	return scope == PlatformTokenRead || scope == PlatformTokenRecoverable || scope == PlatformTokenWrite
}

// PlatformToken authenticates the management API and MCP as its user. Only
// the SHA-256 of the token is kept; the clear prefix is for display.
//
// Ownership: tenant.
type PlatformToken struct {
	ID     uint   `gorm:"primaryKey"`
	UserID uint   `gorm:"index"`
	Name   string `gorm:"size:128"`
	Prefix string `gorm:"size:16"`
	Hash   string `gorm:"uniqueIndex;size:64"`
	// Scope is PlatformTokenRead, PlatformTokenRecoverable or
	// PlatformTokenWrite. SQLite does not enforce the declared length, so
	// widening it from 8 needed no migration.
	Scope      string `gorm:"size:16"`
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
	CreatedAt  time.Time
}
