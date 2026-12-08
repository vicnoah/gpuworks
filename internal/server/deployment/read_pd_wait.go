package deployment

import (
	"encoding/json"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// PinnedPDWait reports the refusal for a PD unit still waiting for its pinned
// cards, with a nil reason when the refusal has been superseded.
func PinnedPDWait(rows Rows, d *store.Deployment, match planning.UnitMatch) (role string, index int, reason *dto.ScheduleReason) {
	if d.State != store.DeployActive || !match.Unfilled() {
		return "", 0, nil
	}
	ev, ok := rows.LatestScheduleEvent(d.ID)
	if !ok || ev.Code != store.EventDeploymentUnschedulable {
		return "", 0, nil
	}
	var wait struct {
		Role    string              `json:"role"`
		Unit    int                 `json:"unit"`
		UnitKey string              `json:"unit_key"`
		Reason  *dto.ScheduleReason `json:"scheduler"`
	}
	if json.Unmarshal([]byte(ev.Data), &wait) != nil || wait.Reason == nil || wait.Reason.Code != scheduler.ReasonPinnedGPUsUnavailable {
		return "", 0, nil
	}
	for _, slot := range match.Slots {
		if slot.Inst != nil || slot.Unit.Role != wait.Role || slot.Unit.Index != wait.Unit || slot.Key != wait.UnitKey {
			continue
		}
		attempts := match.Failed[slot.Key]
		if len(attempts) == 0 || planning.NewestAttempt(attempts).CreatedAt.Before(ev.CreatedAt) {
			return wait.Role, wait.Unit, wait.Reason
		}
		break
	}
	return "", 0, nil
}
