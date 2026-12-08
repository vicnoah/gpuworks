package api

import (
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// listRows is every deployment and instance of the request's tenant with
// what they join against (ADR 0099 decision 6): the server's shared
// snapshot of that tenant (Deps.Lists) when it has one, read for this
// request otherwise. The deployments and instances are the caller's own
// copies; the rows are shared and read-only, and a page reads its progress
// again with ListRows.Fresh.
func (a *apiHandlers) listRows(r *http.Request) (*deployment.ListRows, []store.Deployment, []store.Instance, error) {
	tenant := requestTenant(r)
	if a.d.Lists != nil {
		rows, err := a.d.Lists.TenantRows(tenant)
		if err != nil {
			return nil, nil, nil, err
		}
		return rows, rows.Deployments(), rows.AllInstances(), nil
	}
	rows, err := deployment.ReadTenantListRows(a.d.Store, tenant, a.d.Preparation, a.d.Online)
	if err != nil {
		return nil, nil, nil, err
	}
	return rows, rows.Deployments(), rows.AllInstances(), nil
}

// fleetListRows is listRows over every tenant, for the fleet's views (the
// dashboard and the GPU inventory, ActionFleetRead): cards are occupied
// across tenants (ADR 0099 decision 6).
func (a *apiHandlers) fleetListRows() (*deployment.ListRows, []store.Deployment, []store.Instance, error) {
	if a.d.Lists != nil {
		rows, err := a.d.Lists.Rows()
		if err != nil {
			return nil, nil, nil, err
		}
		return rows, rows.Deployments(), rows.AllInstances(), nil
	}
	rows, err := deployment.ReadListRowsWithConnections(a.d.Store, a.d.Preparation, a.d.Online)
	if err != nil {
		return nil, nil, nil, err
	}
	return rows, rows.Deployments(), rows.AllInstances(), nil
}

// deploymentIDsOf are the ids of deps.
func deploymentIDsOf(deps []*store.Deployment) []uint {
	ids := make([]uint, 0, len(deps))
	for _, d := range deps {
		ids = append(ids, d.ID)
	}
	return ids
}
