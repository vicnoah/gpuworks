package store

import "gorm.io/gorm"

// addBatchTenants gives batches and batch_files their tenant (ADR 0099
// decisions 1 and 3) by rebuilding them from the entities, as migration 265
// does for deployments: tenant_id NOT NULL with its CHECK and no default,
// and the per-tenant indexes. Every existing batch and file is the default
// tenant's: every account and key is until a second tenant can be created.
// The ids are random text, so there is no AUTOINCREMENT record to carry;
// the indexes migrations wrote beside the entities' own are kept. A batch's
// metadata keeps no tenant of its own and is not rebuilt (ADR 0099 decision
// 2). The tenancy marker stays at version 1 (ADR 0099 decision 7).
func addBatchTenants(db *gorm.DB) error {
	keep := tenantRebuild{keepIndexes: true}
	if err := rebuildTable(db, "batch_files", &BatchFile{}, keep); err != nil {
		return err
	}
	return rebuildTable(db, "batches", &Batch{}, keep)
}
