package deployment

import (
	"slices"
	"strings"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// PartitionReshaped reports whether an edit changes how the deployment's
// cards are partitioned: whole cards against a dGPU slice, or the partition
// backend. A slice's size is not a reshape. The controller tears a reshaped
// deployment's old generation down before it starts the new one (the dGPU
// cache and claims are keyed per instance), so such an edit cannot roll.
func PartitionReshaped(dep, next *store.Deployment) bool {
	return (dep.VRAMLimitBytes > 0) != (next.VRAMLimitBytes > 0) || dep.PartitionBackend != next.PartitionBackend || dep.SMLimitPct != next.SMLimitPct
}

// EditPlanInput is what an edit's plan is judged from: the deployment as it
// is, its instances, the edit's changes and the draft revision they were
// made on. Match is how the instances fill the replicas, read only when the
// options depend on how many replicas serve.
type EditPlanInput struct {
	Deployment *store.Deployment
	Instances  []store.Instance
	Match      func() (planning.UnitMatch, error)
	Changes    []dto.DeploymentChange
	Revision   string
	// Reshape is PartitionReshaped of the deployment and the edited one.
	Reshape bool
}

// EditPlan is how an edit with these changes may reach the deployment's
// instances in its current state. An edit with no restart-layer change still
// offers a replacement while instances run an earlier configuration, which
// it otherwise could not reach (ADR 0128 decision 4); its default stays none,
// so an edit that names no apply never restarts for them.
func EditPlan(in EditPlanInput) (dto.DeploymentEditPlan, error) {
	dep := in.Deployment
	plan := dto.DeploymentEditPlan{Changes: in.Changes, Revision: in.Revision, ApplyOptions: []string{}, DefaultApply: string(store.EditApplyNone)}
	if plan.Changes == nil {
		plan.Changes = []dto.DeploymentChange{}
	}
	for _, change := range in.Changes {
		if change.Layer == dto.DeploymentChangeRestart {
			plan.Restart = true
		}
	}
	if dep.State == store.DeployStopped {
		// A stopped deployment has nothing to replace: the edit is saved,
		// and starting it launches the new configuration.
		plan.CanStart = true
		if plan.Restart {
			plan.ApplyOptions = []string{string(store.EditApplyNone)}
		}
		return plan, nil
	}
	plan.OutdatedInstances = planning.OutdatedInstances(dep, in.Instances)
	if !plan.Restart && plan.OutdatedInstances == 0 {
		return plan, nil
	}
	// Only an edit's own restart-layer change makes a replacement its
	// default; instances that lag an earlier save are replaced when asked.
	replaceByDefault := plan.Restart
	if plan.Restart && in.Reshape {
		// The old generation goes before the new one starts: replacing all
		// at once is the only replacement there is.
		plan.ApplyNote = dto.DeploymentEditNotePartition
		plan.ApplyOptions = []string{string(store.EditApplyAll), string(store.EditApplyNone)}
		plan.DefaultApply = string(store.EditApplyAll)
		if dep.DesiredSleep > 0 {
			// Replacing a deployment under a sleep order wakes it; that is
			// asked for, not defaulted to.
			plan.CanWake, plan.DefaultApply = true, string(store.EditApplyNone)
		}
		return plan, nil
	}
	if dep.DesiredSleep > 0 {
		// Asleep, the instances keep the configuration they started with
		// until they are replaced, which wakes them.
		plan.CanWake = true
		plan.ApplyOptions = []string{string(store.EditApplyNone), string(store.EditApplyAll)}
		return plan, nil
	}
	match, err := in.Match()
	if err != nil {
		return plan, err
	}
	incomplete := planning.GroupsIncomplete(in.Instances)
	serving := 0
	for _, slot := range match.Slots {
		if slot.Inst != nil && slot.Inst.State == proto.InstRunning && !incomplete[slot.Inst.UUID] {
			serving++
		}
	}
	if len(match.Slots) >= 2 && serving >= 1 {
		// Replacing one replica at a time keeps the others serving.
		plan.ApplyOptions = []string{string(store.EditApplyRolling), string(store.EditApplyAll), string(store.EditApplyNone)}
		if replaceByDefault {
			plan.DefaultApply = string(store.EditApplyRolling)
		}
		return plan, nil
	}
	// One replica, or none serving (starting, failed): replacing them all
	// at once is all a restart can do.
	plan.ApplyOptions = []string{string(store.EditApplyAll), string(store.EditApplyNone)}
	if replaceByDefault {
		plan.DefaultApply = string(store.EditApplyAll)
	}
	return plan, nil
}

// EditApply is the store edit the request asks for under plan, or the
// refusal of an apply, start or wake the plan does not offer.
func EditApply(plan dto.DeploymentEditPlan, body dto.DeploymentEditRequest) (store.DeploymentEdit, error) {
	apply := body.Apply
	if apply == "" {
		apply = plan.DefaultApply
	}
	allowed := plan.ApplyOptions
	if !plan.Restart && plan.OutdatedInstances == 0 {
		allowed = []string{string(store.EditApplyNone)}
	}
	if !slices.Contains(allowed, apply) {
		return store.DeploymentEdit{}, editApplyInvalid("apply is not one this edit offers", apply, allowed)
	}
	if body.Start && !plan.CanStart {
		return store.DeploymentEdit{}, editApplyInvalid("start applies only to a stopped deployment", "start", allowed)
	}
	if body.Wake && (!plan.CanWake || apply != string(store.EditApplyAll)) {
		return store.DeploymentEdit{}, editApplyInvalid("wake applies only with apply=all to a deployment under a sleep order", "wake", allowed)
	}
	return store.DeploymentEdit{Apply: store.DeploymentEditApply(apply), Start: body.Start, Wake: body.Wake, LaunchConfigChanged: plan.Restart}, nil
}

func editApplyInvalid(fallback, apply string, allowed []string) error {
	return invalid(productError(messages.ErrorDeploymentEditApplyInvalid, fallback, map[string]any{"apply": apply, "options": strings.Join(allowed, ", ")}))
}
