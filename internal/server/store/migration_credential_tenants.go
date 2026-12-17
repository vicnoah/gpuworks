package store

import "gorm.io/gorm"

// addCredentialTenants gives management_sessions, platform_tokens and
// sign_in_tickets their tenant (ADR 0094 decision 4, its step 3), by
// rebuilding the three tables from the entities rather than adding columns,
// as migration 257 does for the account tables (decision 6): SQLite can only
// add a NOT NULL column with a default, and the default would stay on
// upgraded databases, where a credential that forgot its tenant would land
// in the default tenant.
//
// Every existing credential belongs to an account of the default tenant,
// the only tenant there has been, so every row is copied with tenant 1 and
// keeps working: nobody is signed out, and no token changes. The
// AUTOINCREMENT record of platform_tokens is carried over (keepIDSequence),
// and so are indexes earlier migrations wrote as SQL. The tenancy marker
// stays at version 1.
func addCredentialTenants(db *gorm.DB) error {
	keep := tenantRebuild{keepIndexes: true}
	if err := rebuildTable(db, "management_sessions", &ManagementSession{}, keep); err != nil {
		return err
	}
	if err := rebuildTable(db, "platform_tokens", &PlatformToken{}, keep); err != nil {
		return err
	}
	return rebuildTable(db, "sign_in_tickets", &SignInTicket{}, keep)
}
