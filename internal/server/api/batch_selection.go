package api

import (
	"net/http"
	"slices"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// batchLimit is how many resources one synchronous batch request acts on at
// most: the list's page size limit, so the current page always fits
// (docs/dev/batch-operations.md).
const batchLimit = listMaxPageSize

// batchIDs is a batch request's explicit scope, the selection or the current
// page: the ids sorted, each once. It answers the refusal itself and returns
// false when they are no scope: none, a zero id, more than limit.
func batchIDs(w http.ResponseWriter, ids []uint, limit int) ([]uint, bool) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	switch {
	case len(ids) == 0:
		writeProductError(w, http.StatusBadRequest, messages.ErrorBatchSelectionEmpty, "the batch selects nothing", nil)
		return nil, false
	case ids[0] == 0:
		writeProductError(w, http.StatusBadRequest, ErrorFieldInvalid, "ids must be positive", map[string]any{"field": "ids", "detail": "positive integers"})
		return nil, false
	case len(ids) > limit:
		writeBatchTooLarge(w, limit, len(ids))
		return nil, false
	}
	return ids, true
}

// batchFilterMatches checks what a filter scope matches now against the
// total the user confirmed, answering the refusal itself when it is empty,
// over limit or another number.
func batchFilterMatches(w http.ResponseWriter, matched []uint, expected, limit int) bool {
	switch {
	case len(matched) > limit:
		writeBatchTooLarge(w, limit, len(matched))
		return false
	case len(matched) != expected:
		writeProductError(w, http.StatusConflict, messages.ErrorBatchSelectionChanged, "the filter matches another number of resources than confirmed; review the list and confirm again",
			map[string]any{"expected": expected, "matched": len(matched)})
		return false
	case len(matched) == 0:
		writeProductError(w, http.StatusBadRequest, messages.ErrorBatchSelectionEmpty, "the batch selects nothing", nil)
		return false
	}
	return true
}

func writeBatchTooLarge(w http.ResponseWriter, limit, count int) {
	writeProductError(w, http.StatusBadRequest, messages.ErrorBatchSelectionTooLarge, "the batch selects more than its limit; narrow the selection",
		map[string]any{"limit": limit, "count": count})
}
