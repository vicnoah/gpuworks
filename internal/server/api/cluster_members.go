package api

import (
	"context"
	"errors"
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// ClusterMembership lists the control-plane cluster's members and removes or
// replaces one (docs/adr/0137 decision 6). The server's implementation
// changes the membership only through its one membership change; these
// handlers decode, call it, and map its codes onto statuses.
type ClusterMembership interface {
	Members(context.Context) (dto.ClusterMembersResponse, error)
	Remove(context.Context, dto.ClusterMemberRemoveRequest) (dto.ClusterMembershipChangeResponse, error)
	Replace(context.Context, dto.ClusterMemberReplaceRequest) (dto.ClusterMembershipChangeResponse, error)
}

// clusterMembershipStatus is the status each membership code answers with;
// a code not listed, and an error without one, is the membership being
// unavailable for now.
var clusterMembershipStatus = map[string]int{
	messages.ErrorClusterMemberNotFound:             http.StatusNotFound,
	messages.ErrorClusterMemberRemovalBreaksQuorum:  http.StatusConflict,
	messages.ErrorClusterMemberRemovalTooFewMembers: http.StatusConflict,
	messages.ErrorClusterMemberReplacementRefused:   http.StatusConflict,
	messages.ErrorClusterMemberRemovalSelf:          http.StatusConflict,
	messages.ErrorClusterMemberRevocationPending:    http.StatusServiceUnavailable,
	messages.ErrorClusterMembershipUnavailable:      http.StatusServiceUnavailable,
}

func writeClusterMembershipError(w http.ResponseWriter, err error) {
	var product *messages.ProductError
	if errors.As(err, &product) {
		if status, ok := clusterMembershipStatus[product.Code()]; ok {
			writeProductError(w, status, product.Code(), product.Error(), product.Params())
			return
		}
	}
	writeProductError(w, http.StatusServiceUnavailable, messages.ErrorClusterMembershipUnavailable,
		"the cluster membership could not be read or changed now; send the same request again", nil)
}

type clusterMembers struct {
	membership ClusterMembership
}

func (a *clusterMembers) list(w http.ResponseWriter, r *http.Request) {
	members, err := a.membership.Members(r.Context())
	if err != nil {
		writeClusterMembershipError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, members)
}

func (a *clusterMembers) remove(w http.ResponseWriter, r *http.Request) {
	var req dto.ClusterMemberRemoveRequest
	if !decodeClusterRequest(w, r, &req) {
		return
	}
	if !clusterMemberKey(req.KeyFingerprint) {
		writeProductError(w, http.StatusBadRequest, ErrorClusterRequestInvalid, "key_fingerprint must be a member key fingerprint", nil)
		return
	}
	result, err := a.membership.Remove(r.Context(), req)
	if err != nil {
		writeClusterMembershipError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *clusterMembers) replace(w http.ResponseWriter, r *http.Request) {
	var req dto.ClusterMemberReplaceRequest
	if !decodeClusterRequest(w, r, &req) {
		return
	}
	if !clusterMemberKey(req.KeyFingerprint) || !clusterMemberKey(req.ReplacementKeyFingerprint) {
		writeProductError(w, http.StatusBadRequest, ErrorClusterRequestInvalid, "key_fingerprint and replacement_key_fingerprint must be member key fingerprints", nil)
		return
	}
	result, err := a.membership.Replace(r.Context(), req)
	if err != nil {
		writeClusterMembershipError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// clusterMemberKey reports a member key fingerprint as admissions store it:
// 64 lowercase hexadecimal digits.
func clusterMemberKey(key string) bool {
	if len(key) != 64 {
		return false
	}
	for _, c := range key {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
