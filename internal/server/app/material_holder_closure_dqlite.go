//go:build linux && dqlite

package app

import (
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// materialHolderClosure answers the closing reason the holder routes refuse
// under (ADR 0148 decision 1, ADR 0109 decision 19): data superseded by a
// restore refuses every caller, because the old data still admits keys the
// restore revoked; a clock off beyond the limit refuses only callers that
// are not database members, because their read window is judged by this
// member's clock. A negative trust-root verdict is no such reason: a reader
// checks the bytes by digest.
func (r *memberRuntime) materialHolderClosure() materialHolderClosure {
	if r == nil {
		return materialHolderClosure{}
	}
	if r.clusterGeneration != nil && r.clusterGeneration.Err() != nil {
		return materialHolderClosure{code: messages.ErrorClusterDataSuperseded}
	}
	if r.forward != nil && r.forward.closedClock() != nil {
		return materialHolderClosure{code: api.ErrorClusterClockSkew, nonMembersOnly: true}
	}
	return materialHolderClosure{}
}

// newMaterialHolderStatus is a holder route's refusal (ADR 0148 decision
// 1): a 503 carries only the code the answer gave, a closing code of the
// holder (closingMaterialRefusal) or none, never one read into it.
func newMaterialHolderStatus(response *http.Response, text string) *materialReceiverStatus {
	status := newMaterialReceiverStatus(response, text)
	if response.StatusCode == http.StatusServiceUnavailable {
		status.code, status.text = "", text
		if code := response.Header.Get(materialManifestRefusalHeader); closingMaterialRefusal(code) {
			status.code = code
			status.text += " " + code
		}
	}
	return status
}

// closingMaterialRefusal reports a code a closed holder refuses with: its
// data superseded, its clock off beyond the limit, or the cluster
// unavailable to it (ADR 0109 decision 19).
func closingMaterialRefusal(code string) bool {
	switch code {
	case messages.ErrorClusterDataSuperseded, api.ErrorClusterClockSkew, api.ErrorClusterUnavailable:
		return true
	}
	return false
}
