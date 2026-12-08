package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/priority"
)

// EnsureAdmin creates the admin user if none exists, returning (username,
// generatedPassword, created). When created is false the password is "".
// The administrator it creates is a local administrator (User.LocalAdmin) of
// the default tenant, where every account is until tenants can be created
// (ADR 0094).
func (s *Store) EnsureAdmin(username, password string) (string, string, bool, error) {
	t := s.defaultTenant()
	// Startup seeding asks whether the installation has any account at all.
	var count int64
	if err := acrossTenants(s.db).users().Count(&count).Error; err != nil {
		return "", "", false, err
	}
	if count > 0 {
		return username, "", false, nil
	}
	if password == "" {
		var err error
		password, err = auth.NewPassword()
		if err != nil {
			return "", "", false, err
		}
	}
	if err := auth.ValidatePassword(password); err != nil {
		return "", "", false, err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "", "", false, err
	}
	u := &User{TenantID: t.id, Username: username, PasswordHash: hash, Role: "admin", LocalAdmin: true}
	if err := t.db().Create(u).Error; err != nil {
		return "", "", false, err
	}
	return username, password, true, nil
}

// VerifyUser checks a username/password pair.
func (s *Store) VerifyUser(username, password string) (*User, bool) {
	u, err := s.AuthenticateUser(username, password)
	return u, err == nil
}

// AuthenticateUser is TenantStore.AuthenticateUser in the default tenant: a
// password sign-in does not name a tenant yet (ADR 0094).
func (s *Store) AuthenticateUser(username, password string) (*User, error) {
	return s.defaultTenant().AuthenticateUser(username, password)
}

// AuthenticateUser distinguishes rejected credentials from storage failures.
func (t *TenantStore) AuthenticateUser(username, password string) (*User, error) {
	var u User
	if err := t.users(t.db()).Where("username = ?", username).First(&u).Error; err != nil {
		return nil, sessionLookupError(err)
	}
	if !auth.VerifyPassword(password, u.PasswordHash) {
		return nil, ErrNotFound
	}
	// Checked after the password, so a disabled or locked account is told
	// apart only for someone who already proved they hold its password
	// (ADR 0100 decision 1).
	if err := AccountRefusalWithLock(&u, AccountUseSignIn, time.Now().UTC()); err != nil {
		return nil, err
	}
	return &u, nil
}

// apiKeyOwnerRefused answers whether a key's owner refuses the key, with the
// owner's stored role and tenant when it does not (zero for a key without
// an account):
// a nil error when it does not (a locked owner does not),
// errAPIKeyOwnerDisabled for a disabled owner, ErrInvalidAPIKey for an
// owner of another tenant, and the store's error, wrapped, when the
// owner could not be read. It is read on the paths that authenticate a
// long-lived credential (an inference API key): the row's own copy is what
// counts, and a cache in another process reaches it when its TTL runs out
// (ADR 0085 decision 7).
//
// Keys do not record a tenant until step 2 of ADR 0094, so the owner is read
// in the default tenant (credentialOwners, decision 4), and a disabled one
// refuses the key. An owner that is not there is told apart through the
// cross-tenant handle (kind b of decision 5: the key's tenant is its owner's,
// not yet known): an account of another tenant refuses the key, as it refuses
// a session or platform token, while a key with no account row at all (the
// historical user 0 keys of ADR 0073, or an owner deleted outside the API) is
// not refused, since only an account that exists can be disabled.
func apiKeyOwnerRefused(db *gorm.DB, userID uint) (apiKeyOwner, error) {
	if userID == 0 {
		return apiKeyOwner{}, nil
	}
	var owners []User
	if err := credentialOwners(db).Select(slices.Concat(accountStateColumns, []string{"role", "tenant_id"})).Where("id = ?", userID).Limit(1).Find(&owners).Error; err != nil {
		return apiKeyOwner{}, fmt.Errorf("read API key owner: %w", err)
	}
	if len(owners) == 1 {
		// A locked owner's keys keep working (ADR 0100 decision 1).
		if errors.Is(AccountRefusal(&owners[0], AccountUseAPIKey, time.Now().UTC()), ErrUserDisabled) {
			return apiKeyOwner{}, errAPIKeyOwnerDisabled
		}
		return apiKeyOwner{role: owners[0].Role, tenant: owners[0].TenantID}, nil
	}
	var elsewhere int64
	if err := acrossTenants(db).users().Where("id = ?", userID).Count(&elsewhere).Error; err != nil {
		return apiKeyOwner{}, fmt.Errorf("read API key owner: %w", err)
	}
	if elsewhere > 0 {
		return apiKeyOwner{}, ErrInvalidAPIKey
	}
	return apiKeyOwner{}, nil
}

// apiKeyOwner is what the key check reads of a key's owner beside its
// state: its stored role and its tenant.
type apiKeyOwner struct {
	role   string
	tenant TenantID
}

// SetUserPassword replaces a user's password hash, in the default tenant.
func (s *Store) SetUserPassword(username, password string) error {
	return s.defaultTenant().setUserPassword(username, password, false)
}

// RecoverUserPassword is SetUserPassword for the offline reset-password
// command: it also restores the break-glass floor (User.LocalAdmin) of an
// administrator, so whoever can run the server's binary on its host can
// always manage plugins again. A user who is not an administrator keeps the
// flag as it was; it counts only for administrators.
func (s *Store) RecoverUserPassword(username, password string) error {
	return s.defaultTenant().setUserPassword(username, password, true)
}

func (t *TenantStore) setUserPassword(username, password string, restoreFloor bool) error {
	if err := auth.ValidatePassword(password); err != nil {
		return err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	var user User
	err = t.db().Transaction(func(tx *gorm.DB) error {
		if err := t.users(tx).Where("username = ?", username).First(&user).Error; err != nil {
			return sessionLookupError(err)
		}
		if err := t.users(tx).Where("id = ?", user.ID).Update("password_hash", hash).Error; err != nil {
			return err
		}
		if restoreFloor && user.IsAdmin() {
			if err := t.users(tx).Where("id = ?", user.ID).Update("local_admin", true).Error; err != nil {
				return err
			}
		}
		return tx.Where("user_id = ?", user.ID).Delete(&ManagementSession{}).Error
	})
	if err != nil {
		return err
	}
	t.s.publishManagementSession(strconv.FormatUint(uint64(user.ID), 10), "password-changed")
	return nil
}

// CreateAPIKey generates and stores a new API key that reaches every
// deployment, returning the full key once.
func (s *Store) CreateAPIKey(name string, userID uint) (fullKey string, err error) {
	return s.CreateScopedAPIKey(name, userID, APIKeyScope{})
}

// ListAPIKeys returns key metadata (never the secret), revoked keys included.
func (s *Store) ListAPIKeys() ([]APIKey, error) {
	var ks []APIKey
	err := s.db.Order("id desc").Find(&ks).Error
	return ks, err
}

// UserAPIKeys lists only the recorded user's keys, revoked keys included.
func (s *Store) UserAPIKeys(userID uint) ([]APIKey, error) {
	var keys []APIKey
	err := s.reader().Where("user_id = ?", userID).Order("id desc").Find(&keys).Error
	return keys, err
}

// APIKeyOwner returns a key's immutable owner, including a revoked key so
// its owner may repeat a revoke. It never loads the secret hash.
func (s *Store) APIKeyOwner(prefix string) (uint, error) {
	var key APIKey
	err := s.reader().Select("user_id").Where("prefix = ?", prefix).First(&key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, ErrNotFound
	}
	return key.UserID, err
}

// RevokeAPIKey stops a key authenticating, keeping its row (and so its name
// in the usage it has). An unknown prefix returns ErrNotFound; an already
// revoked key remains a no-op.
func (s *Store) RevokeAPIKey(prefix string) error {
	changed := false
	err := s.db.Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&APIKey{}).Where("prefix = ? AND revoked_at IS NULL", prefix).
			Update("revoked_at", time.Now().UTC())
		if result.Error != nil {
			return result.Error
		}
		changed = result.RowsAffected > 0
		if changed {
			return nil
		}
		// The UPDATE acquires SQLite's writer before this existence check, so
		// a concurrent create cannot turn an unmatched target into a live key
		// that we acknowledge without revoking.
		var existing APIKey
		err := tx.Select("id").Where("prefix = ?", prefix).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		return err
	})
	// Forget the key even when the write errored: re-verifying against the
	// database is always safe, trusting a possibly revoked key is not.
	s.apiKeys.forget(prefix)
	if err == nil && changed {
		s.Bus.PublishChange("apikey", prefix, "revoked")
	}
	return err
}

// APIKeyIdentity is who presented a valid API key: the key, its owner and
// the deployments it may call (see Allows). Deployments is shared with the
// cache and must not be modified.
type APIKeyIdentity struct {
	KeyID  uint
	UserID uint
	// Role is the owner's stored role and TenantID the owner's tenant
	// (ADR 0099 decision 4), both read from the owner's row; a key without
	// an account has no role and the default tenant. The role ceiling and
	// the action restrictions of the /v1 batch routes ask with them (ADR
	// 0101 decision 2). Keys resolve only for accounts of the default
	// tenant until ADR 0094 step 2 (credentialOwners).
	Role        string
	TenantID    uint
	Restricted  bool
	Deployments map[uint]struct{}
	// Priority is the key's priority class binding (package priority).
	Priority priority.Binding
}

// ErrInvalidAPIKey is ResolveAPIKey's answer for a secret that is not a
// usable key: no unrevoked key has its prefix, the secret does not match the
// key's hash, or the key's owner refuses it. Any other error from
// ResolveAPIKey is the store's: the key could not be checked, which says
// nothing about the credential.
var ErrInvalidAPIKey = errors.New("invalid API key")

// errAPIKeyOwnerDisabled is ResolveAPIKey's answer for the whole secret of a
// key whose owner is disabled: a refused key (ErrInvalidAPIKey, so a caller
// that only asks that refuses it) that also says why (ErrUserDisabled, which
// the gateway answers as USER_DISABLED, ADR 0085 decision 7). Only the
// secret's holder learns it: it is given after the hash verified.
var errAPIKeyOwnerDisabled = fmt.Errorf("%w: %w", ErrInvalidAPIKey, ErrUserDisabled)

// VerifyAPIKey validates a presented key (prefix lookup + argon2id verify) and
// touches LastUsed. False when the key is invalid or could not be checked.
func (s *Store) VerifyAPIKey(presented string) bool {
	_, err := s.ResolveAPIKey(presented)
	return err == nil
}

// ResolveAPIKey is VerifyAPIKey that also says which key and owner the
// secret belongs to; the gateway attributes each request to them. A refused
// credential is ErrInvalidAPIKey; a failed read is returned wrapped, so the
// caller can tell "send another key" from "send the request again". The key
// of a disabled owner is also ErrUserDisabled. None of them is cached.
func (s *Store) ResolveAPIKey(presented string) (APIKeyIdentity, error) {
	digest := sha256.Sum256([]byte(presented))
	if cached, ok, due := s.apiKeys.lookup(digest); ok {
		if due {
			identity, refused := s.recheckAPIKey(digest, cached)
			if refused != nil {
				return APIKeyIdentity{}, refused
			}
			cached.identity = identity
		}
		s.touchAPIKey(cached.identity.KeyID)
		return cached.identity, nil
	}
	call, leader := s.apiKeys.join(digest)
	if !leader {
		<-call.done
		if call.err == nil {
			s.touchAPIKey(call.identity.KeyID)
		}
		return call.identity, call.err
	}
	defer s.apiKeys.finish(digest, call)
	// Set first, so a check that panics leaves its waiters a failure, never
	// an empty identity without an error.
	call.err = errAPIKeyCheckUnfinished
	call.identity, call.err = s.checkAPIKey(presented, digest)
	return call.identity, call.err
}

// errAPIKeyCheckUnfinished is what waiters get when the check they waited for
// ended without an answer.
var errAPIKeyCheckUnfinished = errors.New("API key check did not finish")

// checkAPIKey is ResolveAPIKey's slow check, run by one caller per secret.
func (s *Store) checkAPIKey(presented string, digest [sha256.Size]byte) (APIKeyIdentity, error) {
	generation := s.apiKeys.snapshot()
	var k APIKey
	if err := s.db.Where("prefix = ? AND revoked_at IS NULL", auth.PrefixOf(presented)).First(&k).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return APIKeyIdentity{}, ErrInvalidAPIKey
		}
		return APIKeyIdentity{}, fmt.Errorf("read API key: %w", err)
	}
	if !verifyAPIKeyHash(presented, k.Hash) {
		return APIKeyIdentity{}, ErrInvalidAPIKey
	}
	identity, err := s.apiKeyIdentity(k)
	if err != nil {
		// Refused or unread, and not cached: a cache entry would outlive an
		// enable.
		return APIKeyIdentity{}, err
	}
	s.apiKeys.remember(generation, digest, identity, k.Prefix)
	s.touchAPIKey(k.ID)
	return identity, nil
}

func (s *Store) touchAPIKey(id uint) {
	if now, due := s.apiKeys.dueLastUsed(id); due {
		s.db.Model(&APIKey{}).Where("id = ?", id).Update("last_used", now)
	}
}
