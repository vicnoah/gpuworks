package store

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// A platform flow that writes a row under a deployment (an instance, an
// event, node requirements, a schedule) writes it in the deployment's
// tenant, through that tenant's handle: the cross-tenant handle never
// inserts (ADR 0099 decision 6). These read the tenant and write the event.

// deploymentTenants is the tenant of each of the deployments ids that
// exists, read across tenants: for a platform flow that writes under them
// (deploymentTenant), for a refusal or timeline that names only the
// caller's tenant's deployments, and for the usage fill.
func deploymentTenants(db *gorm.DB, ids []uint) (map[uint]TenantID, error) {
	out := make(map[uint]TenantID, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []struct {
		ID       uint
		TenantID TenantID
	}
	if err := acrossTenants(db).db.Model(&Deployment{}).Select("id", "tenant_id").Where("id IN ?", ids).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = row.TenantID
	}
	return out, nil
}

// deploymentTenant is the tenant of deployment id, read across tenants by
// a platform flow that then writes a row under the deployment in that
// tenant (ADR 0099 decision 6); ErrNotFound when there is no such
// deployment.
func deploymentTenant(db *gorm.DB, id uint) (TenantID, error) {
	var tenants []TenantID
	if err := acrossTenants(db).db.Model(&Deployment{}).Where("id = ?", id).Limit(1).Pluck("tenant_id", &tenants).Error; err != nil {
		return 0, err
	}
	if len(tenants) == 0 {
		return 0, ErrNotFound
	}
	return tenants[0], nil
}

// errEventWithoutDeployment refuses an event that names no deployment: it
// would have no parent to take its tenant from (ADR 0099 decision 2).
var errEventWithoutDeployment = errors.New("an instance event names no deployment")

// addEventTo writes ev in tx through the handle of tenant, its deployment's
// tenant: an event takes its tenant from its deployment (ADR 0099 decision
// 2), so it names one.
//
// A caller holding a row read without its tenant (a partial select) passes
// 0, and the tenant is read from the deployment.
func addEventTo(tx *gorm.DB, tenant TenantID, ev *InstanceEvent, kind, code string, params map[string]any) error {
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if ev.DeploymentID == 0 {
		return errEventWithoutDeployment
	}
	if tenant == 0 {
		if tenant, err = deploymentTenant(tx, ev.DeploymentID); err != nil {
			return err
		}
	}
	ev.Kind = kind
	ev.Code = strings.TrimSpace(code)
	ev.Data = string(data)
	ev.CreatedAt = time.Now().UTC()
	return markTenant(tx, tenant).Create(ev).Error
}
