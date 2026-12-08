package store

import (
	"crypto/sha256"
	"errors"
	"fmt"

	"gorm.io/gorm"
)

// apiKeyIdentity is who key k is once its secret verified: its owner, who
// must not be refused, and the deployments a restricted key may call. A
// refused owner is ErrInvalidAPIKey (errAPIKeyOwnerDisabled for a disabled
// one); a read that fails is returned wrapped.
func (s *Store) apiKeyIdentity(k APIKey) (APIKeyIdentity, error) {
	owner, err := apiKeyOwnerRefused(s.db, k.UserID)
	if err != nil {
		return APIKeyIdentity{}, err
	}
	tenant := owner.tenant
	if tenant == 0 {
		tenant = DefaultTenantID
	}
	identity := APIKeyIdentity{KeyID: k.ID, UserID: k.UserID, Role: owner.role, TenantID: uint(tenant), Restricted: k.Restricted, Priority: k.priorityBinding()}
	if k.Restricted {
		set, err := apiKeyDeploymentSet(s.db, k.ID)
		if err != nil {
			return APIKeyIdentity{}, fmt.Errorf("read API key scope: %w", err)
		}
		identity.Deployments = set
	}
	return identity, nil
}

// recheckAPIKey reads a cached key's row, owner and scope again, without the
// slow check, so a change another process committed (a revoke, a disabled
// owner, a new scope) reaches this one within apiKeyRecheckEvery. It returns
// the key's current identity, or why it is refused now, in which case the
// cache forgets it. A read that fails keeps the identity that verified: the
// key was valid at most apiKeyCacheTTL ago, and refusing every cached key
// while the database does not answer (an election) would stop the gateway.
func (s *Store) recheckAPIKey(digest [sha256.Size]byte, cached verifiedAPIKey) (APIKeyIdentity, error) {
	generation := s.apiKeys.snapshot()
	var k APIKey
	err := s.db.Where("prefix = ? AND revoked_at IS NULL", cached.prefix).First(&k).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && k.ID != cached.identity.KeyID) {
		s.apiKeys.forget(cached.prefix)
		return APIKeyIdentity{}, ErrInvalidAPIKey
	}
	if err != nil {
		return cached.identity, nil //nolint:nilerr // An unread row keeps the identity verified within apiKeyCacheTTL.
	}
	identity, err := s.apiKeyIdentity(k)
	if errors.Is(err, ErrInvalidAPIKey) {
		s.apiKeys.forget(cached.prefix)
		return APIKeyIdentity{}, err
	}
	if err != nil {
		return cached.identity, nil //nolint:nilerr // As above: an unread owner or scope keeps the verified identity.
	}
	s.apiKeys.refresh(generation, digest, identity)
	return identity, nil
}
