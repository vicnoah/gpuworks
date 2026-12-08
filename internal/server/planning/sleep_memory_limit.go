package planning

import (
	"fmt"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// L1MemoryLimitRefusal is why an L1 sleep of the named instances may not
// proceed under their container memory limits, nil when it may (ADR 0121
// decision 11). An L1 sleep moves an instance's share of the weights into
// its engine's host memory, which its memory cgroup charges, on top of the
// CPU KV tier the engine already holds there and the engine process's own
// host memory; above the limit the kernel kills the engine. An instance's
// weights are the ones its launch was resolved with (LaunchWeightBytes), so
// the refusal and the launch's skipped prewarm are one decision;
// modelWeightBytes stands in for an instance that has no record of them.
// tierBytes is the deployment's, and each rank of a multi-node replica holds
// its own share of the weights and the tier; processBytes is each rank's own
// (deploy.EngineProcessHostBytes, 0 while no engine profile states it). An
// instance launched without a memory limit, already asleep, filling no
// replica, already holding the host buffer of an earlier L1 sleep, or whose
// weights are unknown is not refused. node names an instance's node in the
// refusal.
func L1MemoryLimitRefusal(modelWeightBytes, tierBytes, processBytes int64, named []store.Instance, node func(*store.Instance) string) *SleepRefusal {
	for i := range named {
		in := &named[i]
		if in.SleepLevel > 0 || !proto.InstanceFillsReplica(in.State) || in.L1HostBufferHeld {
			continue
		}
		limit := in.MemoryLimit()
		if limit <= 0 {
			continue
		}
		weightBytes := LaunchWeightBytes(in, modelWeightBytes)
		if weightBytes <= 0 {
			continue
		}
		need := deploy.L1SleepHostNeedBytes(weightBytes, tierBytes, processBytes, in.NNodes)
		if need > limit {
			return &SleepRefusal{Code: messages.ErrorSleepMemoryLimitInsufficient, Params: map[string]any{
				"node":      node(in),
				"limit_gib": fmt.Sprintf("%.1f", float64(limit)/(1<<30)),
				"need_gib":  fmt.Sprintf("%.1f", float64(need)/(1<<30)),
			}}
		}
	}
	return nil
}

// LaunchWeightBytes is the weight total the instance's launch was resolved
// with: the estimator's figure for its plan (runtime weights, every rank's
// share, the replica's experts, template components), which the launch
// decides the startup prewarm by (deploy.ResolveLaunchInput.ModelWeightBytes)
// and the controller records with the instance (ScheduleRecord.Breakdown).
// modelWeightBytes stands in when the record has none.
func LaunchWeightBytes(in *store.Instance, modelWeightBytes int64) int64 {
	if recorded := ReadScheduleRecord(in.ScheduleExpl).Breakdown.WeightBytes; recorded > 0 {
		return recorded
	}
	return modelWeightBytes
}
