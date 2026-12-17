package app

import (
	"context"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/recovery"
)

// recoveryProbe serves the API's manual recovery probe from the recoverer and
// answers with the API's own type: the API sends the round's record as a DTO
// and needs nothing else of the recovery package.
type recoveryProbe struct{ recoverer *recovery.Recoverer }

func (p recoveryProbe) Trigger(ctx context.Context, uuid string) (dto.NodeRecoveryOutcome, error) {
	outcome, err := p.recoverer.Trigger(ctx, uuid)
	return recoveryOutcomeDTO(outcome), err
}

// recoveryOutcomeDTO copies a recovery round into its DTO, field by field.
func recoveryOutcomeDTO(o recovery.Outcome) dto.NodeRecoveryOutcome {
	return dto.NodeRecoveryOutcome{
		NodeUUID: o.NodeUUID, Phase: o.Phase, Action: o.Action,
		Probe: dto.NodeRecoveryProbe{
			Reachable: o.Probe.Reachable, AgentRunning: o.Probe.AgentRunning, AgentInstalled: o.Probe.AgentInstalled,
			ForeignServerURL: o.Probe.ForeignServerURL, Detail: o.Probe.Detail,
		},
		Recovered:   o.Recovered,
		SkippedCode: o.SkippedCode, SkippedReason: o.SkippedReason,
		ErrorCode: o.ErrorCode, Error: o.Error,
	}
}
