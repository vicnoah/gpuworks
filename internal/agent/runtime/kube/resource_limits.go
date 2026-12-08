package kube

import (
	"strconv"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
)

// The platform's requests of every instance pod, in the units below.
const (
	requestCPUMillis   = 500
	requestMemoryBytes = 1 << 30
)

// platformRequests are the requests of every instance pod, rendered from the
// constants above, so the requests and the cap applyResourceLimits holds them
// to are one fact.
func platformRequests() map[string]string {
	memory := strconv.FormatInt(requestMemoryBytes, 10)
	if requestMemoryBytes%(1<<30) == 0 {
		memory = strconv.FormatInt(requestMemoryBytes>>30, 10) + "Gi"
	}
	return map[string]string{"cpu": strconv.FormatInt(requestCPUMillis, 10) + "m", "memory": memory}
}

// applyResourceLimits writes a workload's limits into its container's
// resources (ADR 0121). The requests stay the platform's, so the cluster
// schedules the pod as before, but never above a limit: the API server
// refuses a pod whose request exceeds its limit.
func applyResourceLimits(res *kubeapi.Resources, limits runtime.ResourceLimits) {
	if !limits.Limited() {
		return
	}
	if res.Limits == nil {
		res.Limits = map[string]string{}
	}
	if limits.CPUMillis > 0 {
		res.Limits["cpu"] = strconv.FormatInt(limits.CPUMillis, 10) + "m"
		if limits.CPUMillis < requestCPUMillis {
			res.Requests["cpu"] = res.Limits["cpu"]
		}
	}
	if limits.MemoryBytes > 0 {
		res.Limits["memory"] = strconv.FormatInt(limits.MemoryBytes, 10)
		if limits.MemoryBytes < requestMemoryBytes {
			res.Requests["memory"] = res.Limits["memory"]
		}
	}
}
