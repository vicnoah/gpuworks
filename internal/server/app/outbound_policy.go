package app

import (
	"errors"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/clustersettings"
	"gpuworks.ai/gpuworks/internal/server/replicated"
	"gpuworks.ai/gpuworks/internal/server/serverconfig"
)

var _ api.OutboundPolicyManager = (*serverSettings)(nil)

func (s *serverSettings) OutboundPolicy() (dto.ServerOutboundPolicy, error) {
	if s.cluster != nil {
		return clusterOutboundPolicy(s.cluster), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outboundPolicyLocked()
}

// clusterOutboundPolicy is a cluster member's policy: the replicated one,
// editable through any member (ADR 0120 decision 6).
func clusterOutboundPolicy(cluster *clustersettings.Settings) dto.ServerOutboundPolicy {
	policy := cluster.Current().Outbound
	return dto.ServerOutboundPolicy{RestrictPrivateHosts: policy.RestrictPrivateHosts, AllowPrivateHosts: append([]string{}, policy.AllowPrivateHosts...), Editable: true,
		Revision: serverconfig.OutboundPolicyRevision(policy.RestrictPrivateHosts, policy.AllowPrivateHosts)}
}

func (s *serverSettings) outboundPolicyLocked() (dto.ServerOutboundPolicy, error) {
	out := dto.ServerOutboundPolicy{RestrictPrivateHosts: s.cfg.OutboundRestrictPrivateHosts, AllowPrivateHosts: append([]string{}, s.cfg.OutboundAllowPrivateHosts...), Editable: s.cfg.ConfigPath != ""}
	if !out.Editable {
		return out, nil
	}
	restrict, hosts, revision, err := serverconfig.ReadOutboundPolicy(s.cfg.ConfigPath)
	if err != nil {
		return dto.ServerOutboundPolicy{}, &api.ServerSettingsError{Code: api.ErrorServerOutboundPolicyUnavailable, Fallback: "the outbound policy configuration could not be read"}
	}
	out.RestrictPrivateHosts, out.AllowPrivateHosts, out.Revision = restrict, append([]string{}, hosts...), revision
	return out, nil
}

func (s *serverSettings) UpdateOutboundPolicy(update dto.ServerOutboundPolicyUpdate) (dto.ServerOutboundPolicy, error) {
	if update.RestrictPrivateHosts == nil || update.AllowPrivateHosts == nil || update.Revision == "" {
		return dto.ServerOutboundPolicy{}, &api.ServerSettingsError{Code: api.ErrorServerOutboundPolicyInvalid, Fallback: "provide a restriction mode, a private-host list and the current revision"}
	}
	if s.cfg.ConfigPath == "" && s.cluster == nil {
		return dto.ServerOutboundPolicy{}, &api.ServerSettingsError{Code: api.ErrorServerOutboundPolicyReadOnly, Fallback: "the server was started without an editable configuration file"}
	}
	hosts, err := serverconfig.NormalizeOutboundPrivateHosts(update.AllowPrivateHosts)
	if err != nil {
		return dto.ServerOutboundPolicy{}, &api.ServerSettingsError{Code: api.ErrorServerOutboundPolicyInvalid, Fallback: "enter valid hostnames, IP addresses or CIDR ranges"}
	}
	if s.cluster != nil {
		// Saved for every member, which each enforce within a follow period;
		// a write the member cannot commit is the API's 503.
		err := s.cluster.ReplaceOutbound(clustersettings.OutboundPolicy{RestrictPrivateHosts: *update.RestrictPrivateHosts, AllowPrivateHosts: hosts}, update.Revision)
		if errors.Is(err, replicated.ErrChanged) {
			return dto.ServerOutboundPolicy{}, outboundPolicyError(serverconfig.ErrOutboundPolicyConflict)
		}
		if err != nil {
			return dto.ServerOutboundPolicy{}, err
		}
		return clusterOutboundPolicy(s.cluster), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	revision, err := serverconfig.SaveOutboundPolicy(s.cfg.ConfigPath, *update.RestrictPrivateHosts, hosts, update.Revision)
	if err != nil {
		return dto.ServerOutboundPolicy{}, outboundPolicyError(err)
	}
	// Return the committed policy. Another administrator may change the file
	// immediately afterwards; their next read will then expose a newer revision.
	return dto.ServerOutboundPolicy{RestrictPrivateHosts: *update.RestrictPrivateHosts, AllowPrivateHosts: append([]string{}, hosts...), Editable: true, Revision: revision}, nil
}

func outboundPolicyError(err error) error {
	switch {
	case errors.Is(err, serverconfig.ErrOutboundPolicyConflict):
		return &api.ServerSettingsError{Code: api.ErrorServerOutboundPolicyConflict, Fallback: "the outbound policy changed; reload it before saving"}
	case errors.Is(err, serverconfig.ErrOutboundPolicyInvalid):
		return &api.ServerSettingsError{Code: api.ErrorServerOutboundPolicyInvalid, Fallback: "enter valid hostnames, IP addresses or CIDR ranges"}
	default:
		return &api.ServerSettingsError{Code: api.ErrorServerOutboundPolicyUnavailable, Fallback: "the outbound policy configuration could not be read or saved"}
	}
}
