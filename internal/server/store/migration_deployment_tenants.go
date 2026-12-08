package store

import "gorm.io/gorm"

// addDeploymentTenants gives deployments, deleted_deployments and instances
// their tenant (ADR 0099 decisions 1 and 3), and deployments their owner
// account, by rebuilding the three tables from the entities rather than
// adding columns, as migration 257 does for the account tables (ADR 0094
// decision 6): SQLite can only add a NOT NULL column with a default, and the
// default would stay on upgraded databases, where an insert that forgot its
// tenant would land in the default tenant. Rebuilt, every database has the
// tables the entities describe: tenant_id NOT NULL with its CHECK and no
// default, and owner_account_id NOT NULL with no default and no CHECK.
//
// Every existing row is the default tenant's. A deployment from before
// owners records none: it gets owner 0, which charges no account (the one
// place 0 is written; the dynamic check refuses it on an insert). The
// AUTOINCREMENT records of deployments and instances are carried over, so
// an id given once is not given again (keepIDSequence), and so are the
// indexes earlier migrations wrote as SQL beside the entities' own. Their child tables
// (node requirements, schedules, instance events, the instances' model
// reads) keep no tenant of their own and are not rebuilt (ADR 0099
// decision 2). The tenancy marker stays at version 1 (ADR 0099 decision
// 7).
func addDeploymentTenants(db *gorm.DB) error {
	keep := tenantRebuild{keepIndexes: true}
	owned := keep
	owned.extra = []rebuildColumn{{name: "owner_account_id", value: 0}}
	if err := rebuildTable(db, "deployments", &Deployment{}, owned); err != nil {
		return err
	}
	if err := rebuildTable(db, "deleted_deployments", &DeletedDeployment{}, keep); err != nil {
		return err
	}
	return rebuildTable(db, "instances", &Instance{}, keep)
}
