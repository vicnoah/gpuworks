//go:build linux && dqlite

package app

import (
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// A member that stops, or withdraws its material requests, while it takes a
// push answers that it reached no verdict, with a code, instead of a 422, an
// empty 200 or an unlabelled 503 the sender would take as a verdict (ADR 0148
// decision 9, GWKS-1094).

// withdrawn answers whether this member stopped taking r: its material
// requests were withdrawn, or r's context ended, which a withdrawal also
// does.
func (t *materialRequestTracker) withdrawn(r *http.Request) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closed || r.Context().Err() != nil
}

// refuseMaterialTransferInterrupted answers a push of digest this member
// stopped taking: 503 labelled as reaching no verdict, with
// MATERIAL_TRANSFER_INTERRUPTED in its header and, with its digest, in the
// body.
func refuseMaterialTransferInterrupted(w http.ResponseWriter, digest string) {
	w.Header().Set(materialRefusalHeader, materialRefusalInterrupted)
	w.Header().Set(materialManifestRefusalHeader, messages.ErrorMaterialTransferInterrupted)
	messages.WriteHTTPError(w, http.StatusServiceUnavailable, messages.NewProductError(messages.ErrorMaterialTransferInterrupted,
		"material transfer interrupted", map[string]any{"digest": digest}))
}

// refuseMaterialRequestWithdrawn answers a request a withdrawn tracker did
// not run: 503 labelled as reaching no verdict.
func refuseMaterialRequestWithdrawn(w http.ResponseWriter) {
	w.Header().Set(materialRefusalHeader, materialRefusalInterrupted)
	http.Error(w, "material requests are closed", http.StatusServiceUnavailable)
}
