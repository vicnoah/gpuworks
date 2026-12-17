package store

import (
	"errors"
	"strconv"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/auth"
)

// ErrPlatformAdminRoleFixed: a role change of an account of the default
// tenant. Its administrators are the platform administrators (ADR 0101
// decision 3), so a grant there would make one and a revoke would take one
// away, the local administrator included; neither is an account change
// (ADR 0136 decision 1.2).
var ErrPlatformAdminRoleFixed = errors.New("the role of a default-tenant account is fixed")

// memberRole is the stored role of an account that is not an administrator.
const memberRole = "user"

// GrantAdmin makes the tenant's account id an administrator of its tenant
// (ADR 0136 decision 1.1); RevokeAdmin makes it a member. A missing account,
// or one of another tenant, is ErrNotFound; any account of the default
// tenant is ErrPlatformAdminRoleFixed. An account that already has the role
// is answered as it is, with nothing written. The role and the account's
// state are independent: a disabled or locked account may change role.
// There is no floor of tenant administrators (ADR 0100 decision 4): the last
// one may be revoked, and a platform administrator grants again.
func (t *TenantStore) GrantAdmin(id uint) (*User, error) { return t.setAdmin(id, true) }

// RevokeAdmin is GrantAdmin's reverse.
func (t *TenantStore) RevokeAdmin(id uint) (*User, error) { return t.setAdmin(id, false) }

// setAdmin writes the role in one transaction that reads the account first,
// then, after the commit and only when the role changed, forgets the
// account's cached platform tokens and API key identities in this process
// (they carry the role; other processes within their caches' TTLs, ADR
// 0085 decision 7) and announces the change on the management-session
// topic, so an open stream checks its caller again. A session reads the
// role from the account's row on every request.
func (t *TenantStore) setAdmin(id uint, admin bool) (*User, error) {
	var out User
	changed := false
	err := t.db().Transaction(func(tx *gorm.DB) error {
		if err := t.users(tx).First(&out, id).Error; err != nil {
			return sessionLookupError(err)
		}
		var err error
		changed, err = t.setRoleTx(tx, &out, admin)
		return err
	})
	if err != nil {
		return nil, err
	}
	if changed {
		t.s.apiKeys.forgetUser(out.ID)
		t.s.platformTokens.forgetUser(out.ID)
		t.s.publishManagementSession(strconv.FormatUint(uint64(out.ID), 10), "role-changed")
	}
	return &out, nil
}

// setRoleTx writes u's role in tx, the one place an account's role is set
// (ADR 0136 decision 11.3): ErrPlatformAdminRoleFixed in the default
// tenant, nothing written when u already has it. It reports whether the
// role changed.
func (t *TenantStore) setRoleTx(tx *gorm.DB, u *User, admin bool) (bool, error) {
	if t.id == DefaultTenantID {
		return false, ErrPlatformAdminRoleFixed
	}
	if u.IsAdmin() == admin {
		return false, nil
	}
	role := memberRole
	if admin {
		role = auth.RoleAdmin
	}
	if err := t.updateUserTx(tx, u, map[string]any{"role": role}, time.Now().UTC()); err != nil {
		return false, err
	}
	u.Role = role
	return true, nil
}
