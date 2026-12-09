package store

import "gpuworks.ai/gpuworks/internal/server/tenantscope"

// The tenant handle's scopes of the independent stores (ADR 0099 decision
// 5): ux.db, stats.db, logs.db and metrics.db keep no tenant column, and a
// read of one that answers for a tenant takes the tenant's deployments and
// keys as these types, which only this handle builds.

// DeploymentScope is the tenant's deployments: the live ones and the
// deleted ones (deleted_deployments), whose history the independent stores
// still hold.
func (t *TenantStore) DeploymentScope() (tenantscope.Deployments, error) {
	var live, deleted []uint
	if err := t.deployments(t.reader()).Pluck("id", &live).Error; err != nil {
		return tenantscope.Deployments{}, err
	}
	if err := t.deletedDeployments(t.reader()).Pluck("id", &deleted).Error; err != nil {
		return tenantscope.Deployments{}, err
	}
	return tenantscope.NewDeployments(append(live, deleted...)), nil
}

// KeyScope is the tenant's API keys, revoked ones included, with the
// requests the gateway accepted without a key when the tenant is the
// default one (ADR 0099 decision 4).
func (t *TenantStore) KeyScope() (tenantscope.Keys, error) {
	var ids []uint
	if err := t.keys(t.reader()).Pluck("id", &ids).Error; err != nil {
		return tenantscope.Keys{}, err
	}
	return tenantscope.NewKeys(ids, t.id == DefaultTenantID), nil
}
