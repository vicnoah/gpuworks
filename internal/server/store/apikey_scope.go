package store

import (
	"errors"
	"fmt"
	"slices"

	"gorm.io/gorm"
)

// APIKeyScope is which deployments an API key may call. The zero value is
// every deployment; Restricted limits it to DeploymentIDs.
type APIKeyScope struct {
	Restricted    bool
	DeploymentIDs []uint
}

// UnknownDeploymentsError names the granted deployments that do not exist.
type UnknownDeploymentsError struct{ IDs []uint }

func (e *UnknownDeploymentsError) Error() string {
	return fmt.Sprintf("unknown deployments %v", e.IDs)
}

// ErrAPIKeyScopeEmpty refuses a restricted scope without any deployment: a
// key that can call nothing is never what was meant at creation or edit.
var ErrAPIKeyScopeEmpty = errors.New("a restricted API key needs at least one deployment")

// Allows says whether the key may call deployment id.
func (i APIKeyIdentity) Allows(id uint) bool {
	if !i.Restricted {
		return true
	}
	_, ok := i.Deployments[id]
	return ok
}

// APIKeyScopeByID is the scope of key id, revoked or not, with its tenant,
// for a request the batch sender sends on its behalf without its secret,
// possibly long after the batch was created: a platform flow that reads the
// key by id across tenants (ADR 0099 decision 6). An unknown key is
// ErrNotFound. Cached like ResolveAPIKey.
func (s *Store) APIKeyScopeByID(id uint) (APIKeyIdentity, error) {
	if cached, ok := s.apiKeys.lookupScope(id); ok {
		return cached, nil
	}
	generation := s.apiKeys.snapshot()
	var k APIKey
	if err := acrossTenants(s.db).db.Model(&APIKey{}).Select("id", "tenant_id", "user_id", "prefix", "restricted").Where("id = ?", id).First(&k).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return APIKeyIdentity{}, ErrNotFound
		}
		return APIKeyIdentity{}, err
	}
	identity := APIKeyIdentity{KeyID: k.ID, UserID: k.UserID, TenantID: uint(k.TenantID), Restricted: k.Restricted}
	if k.Restricted {
		set, err := apiKeyDeploymentSet(s.db, k.TenantID, k.ID)
		if err != nil {
			return APIKeyIdentity{}, err
		}
		identity.Deployments = set
	}
	s.apiKeys.rememberScope(generation, identity, k.Prefix)
	return identity, nil
}

// APIKeyGrant is one deployment a restricted key may call, with the names
// the key list shows for it.
type APIKeyGrant struct {
	APIKeyID     uint
	DeploymentID uint
	Name         string
	ServedName   string
}

// normalizeAPIKeyScope returns the scope's deployment IDs sorted and without
// duplicates, refusing a restricted scope without any. An unrestricted scope
// grants nothing explicitly, whatever IDs it carries.
func normalizeAPIKeyScope(scope APIKeyScope) ([]uint, error) {
	if !scope.Restricted {
		return nil, nil
	}
	ids := slices.Clone(scope.DeploymentIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 || ids[0] == 0 {
		return nil, ErrAPIKeyScopeEmpty
	}
	return ids, nil
}

// dropDeploymentGrants removes the deployments' grants inside their delete
// transaction, which reads the deployments across tenants, and returns, per
// deployment, the prefixes of the keys that had one, whose cached scope must
// then be forgotten.
func dropDeploymentGrants(tx *gorm.DB, deploymentIDs []uint) (map[uint][]string, error) {
	var grants []struct {
		DeploymentID uint
		Prefix       string
	}
	across := acrossTenants(tx).db
	if err := across.Model(&APIKey{}).
		Select("g.deployment_id AS deployment_id, api_keys.prefix AS prefix").
		Joins("JOIN api_key_deployments g ON g.api_key_id = api_keys.id").
		Where("g.deployment_id IN ?", deploymentIDs).
		Order("api_keys.id").
		Scan(&grants).Error; err != nil {
		return nil, err
	}
	if err := acrossTenants(tx).db.Where("deployment_id IN ?", deploymentIDs).Delete(&APIKeyDeployment{}).Error; err != nil {
		return nil, err
	}
	out := make(map[uint][]string, len(grants))
	for _, g := range grants {
		out[g.DeploymentID] = append(out[g.DeploymentID], g.Prefix)
	}
	return out, nil
}
