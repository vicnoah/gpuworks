package store

import "gorm.io/gorm"

// addSignInTickets creates sign_in_tickets, the one-time sign-in tickets of
// the identity connectors (ADR 0085 decision 3), and the index on
// user_identities.source that pages one identity source's links in id order.
// Both are new, so nothing is backfilled. The table has its frozen shape:
// migration 310 gives it its tenant.
func addSignInTickets(db *gorm.DB) error {
	if err := db.AutoMigrate(&signInTicketsV253{}); err != nil {
		return err
	}
	if !db.Migrator().HasTable("user_identities") {
		return nil
	}
	return addIdentitySourceIndex(db)
}
