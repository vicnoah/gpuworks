package app

import (
	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/automation"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// automationLimits backs the automation's view of the server's limit
// (automation.Limits) with the module that limits the server and the
// store; it is used only when a module limits the server.
type automationLimits struct {
	platform api.PlatformLimiter
	store    *store.Store
}

func (l automationLimits) PlatformLimit() automation.Limit {
	limit := l.platform.PlatformLimit()
	refusal := limit.Refusal()
	if refusal == nil {
		return automation.Limit{}
	}
	return automation.Limit{Limited: true, Code: refusal.Code(),
		Locked: limit.Access != featuregate.Full && limit.Access != featuregate.ReadOnly}
}

func (l automationLimits) ScheduledReplicasGrow(deploymentID uint, role string, replicas int) (bool, error) {
	dep, err := l.store.GetDeployment(deploymentID)
	if err != nil {
		return false, err
	}
	return planning.ScheduledReplicasGrow(dep, role, replicas), nil
}

// platformLimiter is the module that limits the server, nil without one.
func (a *App) platformLimiter() api.PlatformLimiter {
	if a.ext == nil {
		return nil
	}
	return a.ext.platform
}
