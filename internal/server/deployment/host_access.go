package deployment

import (
	"errors"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// ContainerHostAccess judges the host access a deployment's own container
// overrides state (ADR 0129): each item the platform security setting
// container_host_access does not allow is refused, as is each environment
// key the platform owns whatever the setting says (decision 8), and each
// accepted one is warned about. stored is the deployment an edit changes, nil for a new one:
// an edit may keep the items the stored row already states (decision 6),
// read as the controller launches them (planning.LaunchSourceFromDeployment).
//
// The setting is read only when an item needs it; when it cannot be read the
// answer is an internal error, neither a refusal nor an allowance.
func (s *Service) ContainerHostAccess(overrides deploy.ContainerOverrides, stored *store.Deployment) ([]error, []messages.Warning, error) {
	items := overrides.HostAccess()
	if len(items) == 0 {
		return nil, nil, nil
	}
	kept := map[string]bool{}
	if stored != nil {
		for _, item := range planning.LaunchSourceFromDeployment(stored).Overrides.HostAccess() {
			kept[item.Key()] = true
		}
	}
	var (
		refused  []error
		warnings []messages.Warning
		policy   *store.SecurityPolicy
	)
	for _, item := range items {
		if kept[item.Key()] {
			warnings = append(warnings, item.Warning())
			continue
		}
		if item.Owned {
			// The platform's own key: no setting allows it (decision 8).
			refused = append(refused, invalid(item.Refusal()))
			continue
		}
		if policy == nil {
			read, err := s.d.Store.ReadSecurityPolicy()
			if err != nil {
				return nil, nil, internal(err)
			}
			policy = &read
		}
		if policy.ContainerHostAccess {
			warnings = append(warnings, item.Warning())
		} else {
			refused = append(refused, invalid(item.Refusal()))
		}
	}
	return refused, warnings, nil
}

// CheckContainerHostAccess is ContainerHostAccess for a write: the first
// refusal, or the error that kept the setting from being read. Create and
// edit call it with the request's own overrides, clone with the original's.
func (s *Service) CheckContainerHostAccess(overrides deploy.ContainerOverrides, stored *store.Deployment) error {
	refused, _, err := s.ContainerHostAccess(overrides, stored)
	if err != nil {
		return err
	}
	if len(refused) > 0 {
		return refused[0]
	}
	return nil
}

// CheckClonedHostAccess judges a clone: a new deployment carrying the
// original's container overrides as they are stored, so nothing is kept.
func (s *Service) CheckClonedHostAccess(original *store.Deployment) error {
	return s.CheckContainerHostAccess(planning.LaunchSourceFromDeployment(original).Overrides, nil)
}

// judgeContainerHostAccess reports the request's own host access items on
// the evaluation: refused ones as field errors beside the docker args or the
// mount rows, all at once, and accepted ones as the warnings it answers. An
// edit's preview keeps what the previewed deployment states, as the edit
// would; a deployment gone is previewed as a new one. It answers false when
// the evaluation ended.
func (r *evaluateState) judgeContainerHostAccess(overrides deploy.ContainerOverrides) ([]messages.Warning, bool) {
	if len(overrides.HostAccess()) == 0 {
		return nil, true
	}
	var stored *store.Deployment
	if r.excludeDeployment != 0 {
		dep, err := r.s.d.Store.GetDeployment(r.excludeDeployment)
		switch {
		case err == nil:
			stored = dep
		case !errors.Is(err, store.ErrNotFound):
			r.out.err = internal(err)
			return nil, false
		}
	}
	refused, warnings, err := r.s.ContainerHostAccess(overrides, stored)
	if err != nil {
		r.out.err = err
		return nil, false
	}
	for _, err := range refused {
		field := FieldContainerDocker
		switch {
		case containsProductCode(err, messages.ErrorMountHostPathHostAccessRefused):
			field = FieldContainerMounts
		case containsProductCode(err, messages.ErrorEnvHostAccessRefused), containsProductCode(err, messages.ErrorEnvPlatformOwnedRefused):
			field = FieldContainerEnv
		}
		r.errs.add(field, err)
	}
	return warnings, true
}
