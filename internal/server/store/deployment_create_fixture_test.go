package store

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/nodelabel"
)

// The store's own tests make deployments through these, as the other
// packages' tests do through their createDeployment: in the tenant the row
// names, or the default tenant, and owned by the account it names, or
// account 1. Production code makes a deployment only through a tenant
// handle (TenantStore.CreateDeploymentWithRequirements), owned by the
// account that asks for it (ADR 0099 decision 3).

func (s *Store) CreateDeployment(d *Deployment) (*Deployment, error) {
	return s.CreateDeploymentWithRequirements(d, nil)
}

func (s *Store) CreateDeploymentWithRequirements(d *Deployment, reqs nodelabel.Requirements) (*Deployment, error) {
	return s.fixtureTenant(d).CreateDeploymentWithRequirements(d, reqs)
}

func (s *Store) CreateDeploymentFromTemplate(d *Deployment, reqs nodelabel.Requirements, modelID uint, operations, inputModalities string) (*Deployment, error) {
	return s.fixtureTenant(d).CreateDeploymentFromTemplate(d, reqs, modelID, operations, inputModalities)
}

func (s *Store) fixtureTenant(d *Deployment) *TenantStore {
	tenant := d.TenantID
	if tenant == 0 {
		tenant = DefaultTenantID
	}
	if d.OwnerAccountID == 0 {
		d.OwnerAccountID = 1
	}
	return s.InTenant(tenant)
}

// fixtureDeploymentID is the id of the store's fixture deployment, made the
// first time it is asked for, for a test's instance that stands for a
// replica of no deployment in particular: an instance takes its tenant from
// its deployment (ADR 0099 decision 1), so every instance has one.
func fixtureDeploymentID(t *testing.T, s *Store) uint {
	t.Helper()
	deps, err := s.InTenant(DefaultTenantID).ListDeployments()
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range deps {
		if dep.Name == "fixture" {
			return dep.ID
		}
	}
	dep, err := s.CreateDeployment(&Deployment{Name: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	return dep.ID
}
