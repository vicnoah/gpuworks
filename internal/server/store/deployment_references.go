package store

import (
	"gorm.io/gorm"
)

// DeploymentReference is a deployment that keeps something from being
// deleted (a model it serves, a node it names or runs on), with what an
// operator needs to see to act on it.
type DeploymentReference struct {
	ID    uint
	Name  string
	State DeploymentState
	// TenantID is the deployment's tenant: the reference checks read every
	// tenant's deployments, since platform data is shared, but a refusal
	// names only the caller's (ADR 0099 decision 7).
	TenantID TenantID
	// Instances counts the deployment's instance rows, whatever their state
	// and wherever they run, except those that go together with the thing
	// being deleted (a deleted node's rows only waiting to be removed). A
	// stopped deployment the controller has finished with has none: a row
	// left, even a stopped or failed one, is a teardown the agent has not
	// confirmed or a resource lease still being released
	// (LaunchGates.InferenceNode.AfterInstanceTerminal), which deleting the row
	// here would orphan.
	Instances int
	// CatalogSelectionSnapshot is the deployment's, for what a caller that
	// deletes it must release besides its rows (its managed directories).
	CatalogSelectionSnapshot string
}

// Idle reports whether the deployment is stopped and the controller has
// finished with it (no instance row at all), so deleting it together with
// what it references skips no teardown and orphans no lease.
func (r DeploymentReference) Idle() bool { return r.State == DeployStopped && r.Instances == 0 }

// Deleter is who deletes platform data that the deployments of every
// tenant may reference (a model, a node): the tenant it acts in, and whether
// it is a platform administrator. It decides whether the idle deployments
// that reference the thing may go together with it (ADR 0099 decision 7).
type Deleter struct {
	Tenant TenantID
	// PlatformAdministrator may delete every tenant's idle deployments
	// together with the thing; anyone else only its own tenant's.
	PlatformAdministrator bool
}

// PlatformProcess is the platform deleting on its own (a sweep of nodes
// that left their cluster, a failed provisioning's cleanup): it acts for
// no tenant, as a platform administrator does.
var PlatformProcess = Deleter{PlatformAdministrator: true}

// MayDeleteWith reports whether d may delete the deployments refs together
// with what they reference: there are some, every one is Idle, and every
// one is in d's tenant unless d is a platform administrator. Otherwise the
// whole deletion is refused, whichever tenant asks.
func (d Deleter) MayDeleteWith(refs []DeploymentReference) bool {
	if !allIdle(refs) {
		return false
	}
	if d.PlatformAdministrator {
		return true
	}
	for _, ref := range refs {
		if ref.TenantID != d.Tenant {
			return false
		}
	}
	return true
}

// allIdle reports whether there are references and every one is Idle.
func allIdle(refs []DeploymentReference) bool {
	for _, ref := range refs {
		if !ref.Idle() {
			return false
		}
	}
	return len(refs) > 0
}

// deploymentReferences reads the deployments selected by where (id order)
// with each one's instance rows counted: two queries, however many
// deployments there are. counted, when not nil, narrows the instance rows
// counted: rows that go together with the thing being deleted keep nothing.
func deploymentReferences(tx *gorm.DB, where, counted func(*gorm.DB) *gorm.DB) ([]DeploymentReference, error) {
	var deps []Deployment
	if err := acrossTenants(tx).db.Scopes(where).Select("ID", "Name", "State", "TenantID", "CatalogSelectionSnapshot").Order("id").Find(&deps).Error; err != nil {
		return nil, err
	}
	if len(deps) == 0 {
		return nil, nil
	}
	ids := make([]uint, len(deps))
	for i, dep := range deps {
		ids[i] = dep.ID
	}
	var counts []struct {
		DeploymentID uint
		N            int
	}
	count := acrossTenants(tx).db.Model(&Instance{}).Select("deployment_id, COUNT(*) AS n").Where("deployment_id IN ?", ids)
	if counted != nil {
		count = count.Scopes(counted)
	}
	if err := count.Group("deployment_id").Scan(&counts).Error; err != nil {
		return nil, err
	}
	rows := make(map[uint]int, len(counts))
	for _, c := range counts {
		rows[c.DeploymentID] = c.N
	}
	out := make([]DeploymentReference, len(deps))
	for i, dep := range deps {
		out[i] = DeploymentReference{ID: dep.ID, Name: dep.Name, State: dep.State, TenantID: dep.TenantID, Instances: rows[dep.ID], CatalogSelectionSnapshot: dep.CatalogSelectionSnapshot}
	}
	return out, nil
}
