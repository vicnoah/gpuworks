package api

import (
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// writeAccountRefusal answers err with 403 and its code when it is an
// account refusal the account's holder is told (store.AccountRefusalError),
// and reports whether it did.
func writeAccountRefusal(w http.ResponseWriter, err error) bool {
	pe, ok := store.AccountRefusalError(err)
	if ok {
		writeProductError(w, http.StatusForbidden, pe.Code(), pe.Error(), pe.Params())
	}
	return ok
}
