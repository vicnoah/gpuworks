// Package tenantscope says which rows of the independent stores (ux.db,
// stats.db, logs.db, metrics.db) are one tenant's (ADR 0099 decision 5).
// Those stores keep no tenant column: a row's tenant follows from the
// deployment or the API key it names. The store's tenant handle reads the
// tenant's deployment ids (deleted ones included) and key ids and returns
// them as these types (store.TenantStore.DeploymentScope, KeyScope); a read
// of an independent store that answers for one tenant takes only them, so a
// list of ids written by hand never reaches it.
//
// The package is a leaf (it imports nothing from this repository) because
// the stores that take these types must not import the store. Go cannot
// keep the constructors to one package, so the architecture check does:
// tenant_scopes_built_outside_store counts the calls of New* outside the
// store's tenant handle and tests (scripts/arch-constraints.md). The zero
// value of each type is the empty scope: it names nothing.
package tenantscope

import "slices"

// Deployments is one tenant's deployments, live and deleted.
type Deployments struct {
	ids []uint // sorted, unique
}

// NewDeployments is the scope of ids. Only the store's tenant handle calls
// it (DeploymentScope).
func NewDeployments(ids []uint) Deployments {
	return Deployments{ids: sortedUnique(ids)}
}

// IDs is the scope's deployment ids in ascending order, a copy.
func (d Deployments) IDs() []uint { return slices.Clone(d.ids) }

// Keys is one tenant's API keys, revoked ones included, and whether the
// requests the gateway accepted without a key are the tenant's: they are the
// default tenant's (ADR 0099 decision 4).
type Keys struct {
	ids     []uint // sorted, unique
	keyless bool
}

// NewKeys is the scope of ids, with keyless requests when keyless is set.
// Only the store's tenant handle calls it (KeyScope).
func NewKeys(ids []uint, keyless bool) Keys {
	return Keys{ids: sortedUnique(ids), keyless: keyless}
}

// IDs is the scope's key ids in ascending order, a copy; 0 is not among
// them (Keyless).
func (k Keys) IDs() []uint { return slices.Clone(k.ids) }

// Keyless reports whether requests without a key are in the scope.
func (k Keys) Keyless() bool { return k.keyless }

func sortedUnique(ids []uint) []uint {
	out := make([]uint, 0, len(ids))
	for _, id := range ids {
		if id != 0 {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
