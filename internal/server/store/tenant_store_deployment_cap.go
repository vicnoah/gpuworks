package store

import (
	"strconv"

	"gorm.io/gorm"
)

// DeploymentCapError is a deployment insert refused because the tenant
// already holds Max deployments not being deleted (Held): a count limit on
// deployments (ADR 0102 decision 2) counted again in the transaction that
// inserts, so two concurrent creates never both pass it.
type DeploymentCapError struct {
	Max, Held int64
}

func (e *DeploymentCapError) Error() string {
	return "the tenant holds " + strconv.FormatInt(e.Held, 10) + " deployments, its limit is " + strconv.FormatInt(e.Max, 10)
}

// WithDeploymentCap is t whose deployment inserts (the create and clone use
// cases) first count, in the inserting transaction, the tenant's
// deployments not being deleted, stopped ones included, and refuse with
// *DeploymentCapError an insert that would take the count past max.
// idx_deployments_tenant serves the count.
func (t *TenantStore) WithDeploymentCap(max int64) *TenantStore {
	c := *t
	c.deploymentCap = &max
	return &c
}

// deploymentRoom refuses the insert of one more deployment past the cap,
// inside the inserting transaction tx; nil without a cap.
func (t *TenantStore) deploymentRoom(tx *gorm.DB) error {
	if t.deploymentCap == nil {
		return nil
	}
	var held int64
	if err := t.deployments(tx).Where("desired_state <> ?", string(DeployDeleting)).Count(&held).Error; err != nil {
		return err
	}
	if held+1 > *t.deploymentCap {
		return &DeploymentCapError{Max: *t.deploymentCap, Held: held}
	}
	return nil
}
