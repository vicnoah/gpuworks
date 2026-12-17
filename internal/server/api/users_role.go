package api

import (
	"errors"
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// An account's role (ADR 0136 decision 1): POST /api/v1/users/{id}/grant-admin
// makes it an administrator of its tenant, /revoke-admin a member. Both are
// users.manage, take no body and answer the account. In the default tenant
// both are 409 PLATFORM_ADMIN_ROLE_FIXED, whoever asks: its administrators
// are the platform administrators. A platform administrator names another
// tenant with ?tenant_id= (accountTenant).

// grantAdmin makes the account an administrator of its tenant.
func (a *apiHandlers) grantAdmin(w http.ResponseWriter, r *http.Request) {
	a.setAdmin(w, r, true)
}

// revokeAdmin makes the account a member of its tenant.
func (a *apiHandlers) revokeAdmin(w http.ResponseWriter, r *http.Request) {
	a.setAdmin(w, r, false)
}

func (a *apiHandlers) setAdmin(w http.ResponseWriter, r *http.Request, admin bool) {
	id, ok := a.userIDFromPath(w, r)
	if !ok {
		return
	}
	tenant, ok := a.accountTenant(w, r, auth.ActionUsersManage)
	if !ok {
		return
	}
	change, action := tenant.RevokeAdmin, "revoke_admin"
	if admin {
		change, action = tenant.GrantAdmin, "grant_admin"
	}
	u, err := change(id)
	if errors.Is(err, store.ErrPlatformAdminRoleFixed) {
		writeProductError(w, http.StatusConflict, ErrorPlatformAdminRoleFixed,
			"the default tenant's administrators are the platform administrators, so no role of its accounts can be changed", map[string]any{"id": id})
		return
	}
	if writeAccountWriteError(w, id, err) {
		return
	}
	a.logAccountChange(r, tenant, action, id, "")
	writeUser(w, tenant, u)
}
