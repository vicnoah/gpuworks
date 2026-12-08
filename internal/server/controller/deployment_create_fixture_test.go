package controller

import (
	"testing"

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

// fixtureDeploymentID is the id of the store's fixture deployment, made the
// first time it is asked for, for a test's instance that stands for a
// replica of no deployment in particular: an instance takes its tenant from
// its deployment (ADR 0099 decision 1), so every instance has one.
func fixtureDeploymentID(t *testing.T, st *store.Store) uint {
	t.Helper()
	deps, err := st.InTenant(store.DefaultTenantID).ListDeployments()
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range deps {
		if dep.Name == "fixture" {
			return dep.ID
		}
	}
	dep, err := createDeployment(st, &store.Deployment{Name: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	return dep.ID
}
