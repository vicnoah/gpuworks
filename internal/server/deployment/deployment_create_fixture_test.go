package deployment

import (
	"gpuworks.ai/gpuworks/internal/server/nodelabel"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// createDeployment writes d as a test's fixture: in the tenant it names, or
// the default tenant, and owned by the account it names, or account 1. The
// store makes a deployment only through a tenant handle, owned by the
// account that asks for it (ADR 0099 decision 3); the server's own path is
// the deployment package's create and clone use cases.
func createDeployment(st *store.Store, d *store.Deployment) (*store.Deployment, error) {
	return createDeploymentWithRequirements(st, d, nil)
}

// createDeploymentWithRequirements is createDeployment with node
// requirements.
func createDeploymentWithRequirements(st *store.Store, d *store.Deployment, reqs nodelabel.Requirements) (*store.Deployment, error) {
	tenant := d.TenantID
	if tenant == 0 {
		tenant = store.DefaultTenantID
	}
	if d.OwnerAccountID == 0 {
		d.OwnerAccountID = 1
	}
	return st.InTenant(tenant).CreateDeploymentWithRequirements(d, reqs)
}

// testCaller is the caller the package's tests create and clone as: an
// account of the default tenant.
var testCaller = Caller{Tenant: store.DefaultTenantID, Account: 1}
