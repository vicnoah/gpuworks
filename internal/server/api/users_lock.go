package api

import (
	"errors"
	"net/http"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Account locks (ADR 0100). An administrator locks an account for a
// reason, until a time or until it is unlocked: its sessions end at once
// and its sign-in and platform tokens are refused, while its inference API
// keys keep working. Revoking all of an account's keys is the separate
// step that stops them. users.manage, like disable and enable.

// lockUser locks an account: {reason, until?}.
func (a *apiHandlers) lockUser(w http.ResponseWriter, r *http.Request) {
	id, ok := a.userIDFromPath(w, r)
	if !ok {
		return
	}
	tenant, ok := a.accountTenant(w, r, auth.ActionUsersManage)
	if !ok {
		return
	}
	var req dto.LockUserRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	u, err := tenant.LockUser(id, req.Reason, req.Until)
	switch {
	case errors.Is(err, store.ErrStateReasonInvalid):
		writeProductError(w, http.StatusBadRequest, ErrorStateReasonInvalid,
			"reason must be admin, policy or security", map[string]any{"reason": req.Reason})
		return
	case errors.Is(err, store.ErrLockUntilInvalid):
		writeProductError(w, http.StatusBadRequest, ErrorAccountLockUntilInvalid,
			"until must be after now", map[string]any{"until": req.Until.UTC().Format(time.RFC3339Nano)})
		return
	}
	if writeAccountWriteError(w, id, err) {
		return
	}
	a.logAccountChange(r, tenant, "lock", id, "")
	writeUser(w, tenant, u)
}

// unlockUser unlocks an account; one that is not locked is answered as it
// is.
func (a *apiHandlers) unlockUser(w http.ResponseWriter, r *http.Request) {
	id, ok := a.userIDFromPath(w, r)
	if !ok {
		return
	}
	tenant, ok := a.accountTenant(w, r, auth.ActionUsersManage)
	if !ok {
		return
	}
	u, err := tenant.UnlockUser(id)
	if writeAccountWriteError(w, id, err) {
		return
	}
	a.logAccountChange(r, tenant, "unlock", id, "")
	writeUser(w, tenant, u)
}

// revokeUserAPIKeys revokes every unrevoked API key of an account in one
// write and answers how many, with the account.
func (a *apiHandlers) revokeUserAPIKeys(w http.ResponseWriter, r *http.Request) {
	id, ok := a.userIDFromPath(w, r)
	if !ok {
		return
	}
	tenant, ok := a.accountTenant(w, r, auth.ActionUsersManage)
	if !ok {
		return
	}
	u, n, err := tenant.RevokeUserAPIKeys(id)
	if writeAccountWriteError(w, id, err) {
		return
	}
	a.logAccountChange(r, tenant, "revoke_api_keys", id, "")
	items, err := userDTOs(tenant, []store.User{*u})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, dto.RevokedAPIKeys{Revoked: n, User: items[0]})
}

// The codes of a lock's input (ADR 0100 decision 2).
const (
	ErrorAccountLockUntilInvalid = messages.ErrorAccountLockUntilInvalid
	ErrorStateReasonInvalid      = messages.ErrorStateReasonInvalid
)
