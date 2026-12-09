package store

import "gorm.io/gorm"

// addAPIKeyTenants gives api_keys their tenant (ADR 0099 decisions 1 and
// 3) by rebuilding the table from the entity, as migration 265 does for
// deployments (addDeploymentTenants): tenant_id NOT NULL with its CHECK and
// no default. Every existing key is the default tenant's: every account is
// until a second tenant can be created, and the default key has no owner.
// The AUTOINCREMENT record is carried over, so a key id given once is not
// given again (keepIDSequence), and so are the indexes migrations wrote
// beside the entity's own. The grants (api_key_deployments) keep no tenant
// of their own and are not rebuilt (ADR 0099 decision 2). The tenancy
// marker stays at version 1 (ADR 0099 decision 7).
func addAPIKeyTenants(db *gorm.DB) error {
	return rebuildTable(db, "api_keys", &APIKey{}, tenantRebuild{keepIndexes: true})
}
