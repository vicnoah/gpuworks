package api

import (
	"errors"
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// inUseRefusal is a refused deletion as the caller of r reads it: the code
// and the users by kind the deletion's own read decided (ADR 0138 decision
// 4), listing only those the caller's tenant may see.
func inUseRefusal(r *http.Request, refused *store.InUseError) *messages.ProductError {
	return messages.WrapProductError(refused.Code, refused.Error(), refused.Params(requestTenant(r)), refused)
}

// writeInUse answers err with 409 and its code and params when it is a
// refused deletion (*store.InUseError), and reports whether it was.
func writeInUse(w http.ResponseWriter, r *http.Request, err error) bool {
	var refused *store.InUseError
	if !errors.As(err, &refused) {
		return false
	}
	writeErr(w, http.StatusConflict, inUseRefusal(r, refused))
	return true
}
