package api

import (
	"errors"
	"net/http"
	"strconv"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// tenantIDParam is the query parameter with which a platform administrator
// names the tenant whose accounts a /api/v1/users… request reads and writes
// (ADR 0136 decision 2).
const tenantIDParam = "tenant_id"

// The refusals of tenantIDParam from a caller other than a platform
// administrator, one per action of the account routes, built once.
var (
	usersReadTenantRefused   = actionNotAllowed(auth.ActionUsersRead.Name(), "")
	usersManageTenantRefused = actionNotAllowed(auth.ActionUsersManage.Name(), "")
)

// accountTenant is the store's handle on the tenant whose accounts the
// request reads and writes (ADR 0136 decision 2), for a route of action act
// (users.read or users.manage):
//
//   - without ?tenant_id=, the caller's own tenant (callerTenant);
//   - with it, from a platform administrator, the tenant it names; a value
//     that is not one positive integer, or names no tenant, is 404
//     TENANT_NOT_FOUND (with the id when it is a number);
//   - with it, from anyone else, 403 ACTION_NOT_ALLOWED naming act, even
//     when it names the caller's own tenant, so the parameter means one
//     thing only.
//
// It writes the refusal and answers false when there is one.
func (a *apiHandlers) accountTenant(w http.ResponseWriter, r *http.Request, act auth.Action) (*store.TenantStore, bool) {
	values, named := r.URL.Query()[tenantIDParam]
	if !named {
		return a.callerTenant(r), true
	}
	claims, _ := a.claimsFromRequest(r)
	if !claims.PlatformAdministrator() {
		refusal := usersManageTenantRefused
		if act == auth.ActionUsersRead {
			refusal = usersReadTenantRefused
		}
		writeErr(w, http.StatusForbidden, refusal)
		return nil, false
	}
	if len(values) != 1 {
		writeProductError(w, http.StatusNotFound, ErrorTenantNotFound, "no tenant has this id", nil)
		return nil, false
	}
	id, err := strconv.ParseUint(values[0], 10, 32)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != values[0] {
		writeProductError(w, http.StatusNotFound, ErrorTenantNotFound, "no tenant has this id", nil)
		return nil, false
	}
	tenant := store.TenantID(id)
	if _, err := a.d.Store.TenantByID(r.Context(), tenant); err != nil {
		if errors.Is(err, store.ErrTenantNotFound) {
			writeProductError(w, http.StatusNotFound, ErrorTenantNotFound, "no tenant has this id", map[string]any{"tenant_id": id})
			return nil, false
		}
		writeErr(w, http.StatusInternalServerError, err)
		return nil, false
	}
	return a.d.Store.InTenant(tenant), true
}
