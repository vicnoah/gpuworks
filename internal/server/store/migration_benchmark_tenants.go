package store

import "gorm.io/gorm"

// addBenchmarkTenants gives benchmark_runs their tenant (ADR 0099 decisions
// 1 and 3) by rebuilding the table from the entity, as migration 265 does
// for deployments: tenant_id NOT NULL with its CHECK and no default, and
// the per-tenant indexes. Every existing run is the default tenant's: every
// account is until a second tenant can be created. The AUTOINCREMENT record
// is carried over, so a run id given once is not given again (its detail
// files and staging directories are named by it), and so are the indexes
// migrations wrote beside the entity's own. A run's points keep no tenant
// of their own and are not rebuilt (ADR 0099 decision 2). The tenancy
// marker stays at version 1 (ADR 0099 decision 7).
func addBenchmarkTenants(db *gorm.DB) error {
	return rebuildTable(db, "benchmark_runs", &BenchmarkRun{}, tenantRebuild{keepIndexes: true})
}
