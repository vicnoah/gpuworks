package store

import (
	"time"

	"gorm.io/gorm"
)

// The credential rows found before their tenant is known (ADR 0094 decision
// 5, kind (b)): a management session, platform token or sign-in ticket by
// its hash. The row names its tenant; what follows reads the account in it
// (credentialAccounts). The sweeps by expiry run across every tenant (kind
// (c)). Each function is a listed call site in scripts/arch-constraints.md.

// sessionByHash is the live management session with hash.
func sessionByHash(db *gorm.DB, hash string, now time.Time) (*ManagementSession, error) {
	var session ManagementSession
	if err := acrossTenants(db).db.Where("token_hash = ? AND expires_at > ? AND absolute_expires_at > ?", hash, now, now).First(&session).Error; err != nil {
		return nil, sessionLookupError(err)
	}
	return &session, nil
}

// deleteSessionByHash ends the session with hash, a sign-out of the
// presented login.
func deleteSessionByHash(db *gorm.DB, hash string) error {
	return acrossTenants(db).db.Where("token_hash = ?", hash).Delete(&ManagementSession{}).Error
}

// sweepExpiredSessions deletes every tenant's expired sessions.
func sweepExpiredSessions(db *gorm.DB, now time.Time) error {
	return acrossTenants(db).db.Where("expires_at <= ? OR absolute_expires_at <= ?", now, now).Delete(&ManagementSession{}).Error
}

// platformTokenByHash is the platform token with hash.
func platformTokenByHash(db *gorm.DB, hash string, token *PlatformToken) error {
	return acrossTenants(db).db.Where("hash = ?", hash).First(token).Error
}

// sweepExpiredSignInTickets deletes every tenant's expired sign-in tickets.
func sweepExpiredSignInTickets(db *gorm.DB, now time.Time) error {
	return acrossTenants(db).db.Where("expires_at <= ?", now).Delete(&SignInTicket{}).Error
}

// signInTicketSeen counts the sign-in tickets with hash, zero or one.
func signInTicketSeen(db *gorm.DB, hash string) (int64, error) {
	var seen int64
	err := acrossTenants(db).db.Model(&SignInTicket{}).Where("token_hash = ?", hash).Count(&seen).Error
	return seen, err
}

// signInTicketByHash is the sign-in ticket with hash.
func signInTicketByHash(db *gorm.DB, hash string, ticket *SignInTicket) error {
	return acrossTenants(db).db.Where("token_hash = ?", hash).First(ticket).Error
}

// deleteSignInTicket spends the sign-in ticket with hash; RowsAffected says
// whether this call removed it.
func deleteSignInTicket(db *gorm.DB, hash string) *gorm.DB {
	return acrossTenants(db).db.Where("token_hash = ?", hash).Delete(&SignInTicket{})
}
