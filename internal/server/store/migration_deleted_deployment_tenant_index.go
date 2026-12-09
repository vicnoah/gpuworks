package store

import "gorm.io/gorm"

// addDeletedDeploymentTenantIndex indexes deleted_deployments by tenant.
// TenantStore.DeploymentScope reads a tenant's deleted deployments on every
// request looked up by trace or request id, and the table only grows: a
// deployment's row stays for the history it leaves behind. Without the
// index that read scans every tenant's rows; with it, it reads the
// tenant's alone, which still grow with its history (ADR 0099 实施状态).
// The statement is the one GORM writes for the entity's index tag, so this
// index and the one migration 265 now builds from the entity read the
// same; a database whose 265 ran before the entity named the index gets
// it here.
func addDeletedDeploymentTenantIndex(db *gorm.DB) error {
	m := db.Migrator()
	if !m.HasTable("deleted_deployments") || m.HasIndex("deleted_deployments", "idx_deleted_deployments_tenant") {
		return nil
	}
	return db.Exec("CREATE INDEX `idx_deleted_deployments_tenant` ON `deleted_deployments`(`tenant_id`)").Error
}
