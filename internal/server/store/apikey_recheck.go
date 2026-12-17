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
	owner, err := apiKeyOwnerRefused(s.db, k.TenantID, k.UserID)
	if err != nil {
		return APIKeyIdentity{}, err
	}
	identity := APIKeyIdentity{KeyID: k.ID, UserID: k.UserID, Role: owner.role, TenantID: uint(k.TenantID), Restricted: k.Restricted, Priority: k.priorityBinding()}
	if k.Restricted {
		set, err := apiKeyDeploymentSet(s.db, k.TenantID, k.ID)
		if err != nil {
			return APIKeyIdentity{}, fmt.Errorf("read API key scope: %w", err)
		}
		identity.Deployments = set
	}
	return identity, nil
}

// errAPIKeyUnconfirmed is ResolveAPIKey's answer for a cached key whose row
// has not been read successfully for apiKeyUnconfirmedLimit: the key could
// not be checked, which says nothing about the credential (not
// ErrInvalidAPIKey; the gateway answers it as unavailable). When a re-read
// just failed, the read's error is wrapped with it.
var errAPIKeyUnconfirmed = errors.New("API key not re-read within the unconfirmed limit")

// cachedAPIKey answers a presented secret from its cache entry, as lookup
// told the caller to use it.
func (s *Store) cachedAPIKey(digest [sha256.Size]byte, cached verifiedAPIKey, use cachedKeyUse) (APIKeyIdentity, error) {
	switch use {
	case cachedKeyReread:
		call := cached.rereading
		defer s.apiKeys.finishReread(digest, call)
		// Set first, so a re-read that panics leaves its waiters a failure.
		call.err = errAPIKeyCheckUnfinished
		call.identity, call.err = s.recheckAPIKey(digest, cached)
		return call.identity, call.err
	case cachedKeyWait:
		<-cached.rereading.done
		return cached.rereading.identity, cached.rereading.err
	case cachedKeyRefuse:
		return APIKeyIdentity{}, errAPIKeyUnconfirmed
	default:
		return cached.identity, nil
	}
}

// recheckAPIKey reads a cached key's row, owner and scope again, without the
// slow check, so a change another process committed (a revoke, a disabled
// owner, a new scope) reaches this one within apiKeyRecheckEvery. What it
// does with the answer goes by APIKeyCheckOutcome, the one place that tells
// a refusal from a read that decided nothing:
//   - accepted: the entry is confirmed and takes the identity read now;
//   - refused: the cache forgets the key and the refusal is returned;
//   - unchecked (a read failed): the identity that verified is kept while
//     the key was last read successfully less than apiKeyUnconfirmedLimit
//     ago, since refusing every cached key at the first read the database
//     does not answer (an election) would stop the gateway. Past that the
//     read's error is returned, wrapped with errAPIKeyUnconfirmed, and the
//     entry stays cached, so a later re-read that succeeds restores the key
//     without the slow check.
func (s *Store) recheckAPIKey(digest [sha256.Size]byte, cached verifiedAPIKey) (APIKeyIdentity, error) {
	generation := s.apiKeys.snapshot()
	identity, err := s.rereadAPIKey(cached)
	switch APIKeyCheckOutcome(err) {
	case CheckAccepted:
		s.apiKeys.refresh(generation, digest, identity)
		return identity, nil
	case CheckRefused:
		s.apiKeys.forget(cached.prefix)
		return APIKeyIdentity{}, err
	default:
		return s.unreadAPIKey(cached, err)
	}
}

// rereadAPIKey reads a cached key's current identity: ErrInvalidAPIKey when
// its row is gone (revoked) or now another key's, or its owner refuses it;
// a failed read is returned wrapped.
func (s *Store) rereadAPIKey(cached verifiedAPIKey) (APIKeyIdentity, error) {
	var k APIKey
	err := apiKeyByPrefix(s.db, cached.prefix).First(&k).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && k.ID != cached.identity.KeyID) {
		return APIKeyIdentity{}, ErrInvalidAPIKey
	}
	if err != nil {
		return APIKeyIdentity{}, fmt.Errorf("re-read API key: %w", err)
	}
	return s.apiKeyIdentity(k)
}

// unreadAPIKey answers a re-read of a cached key that failed with err: the
// identity that verified while the key is confirmed within
// apiKeyUnconfirmedLimit, the read's error after that.
func (s *Store) unreadAPIKey(cached verifiedAPIKey, err error) (APIKeyIdentity, error) {
	if s.apiKeys.clock().Sub(cached.confirmed) < apiKeyUnconfirmedLimit {
		return cached.identity, nil
	}
	return APIKeyIdentity{}, fmt.Errorf("%w: %w", errAPIKeyUnconfirmed, err)
}
