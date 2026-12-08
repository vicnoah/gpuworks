package inferencecatalog

import (
	"fmt"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// validateResourceLimits checks a spec's container limits (ADR 0121) with the
// rule a deployment's own are held to: 0 states none, -1 is no limit, and
// anything else must be a positive amount.
func validateResourceLimits(modelID string, spec *InferenceSpec) error {
	for _, field := range []struct {
		key, code string
		value     int64
	}{
		{"cpu_limit_millis", messages.ErrorCatalogCPULimitInvalid, spec.CPULimitMillis},
		{"memory_limit_bytes", messages.ErrorCatalogMemoryLimitInvalid, spec.MemoryLimitBytes},
	} {
		if field.value >= deploy.ResourceNoLimit {
			continue
		}
		return messages.NewProductError(field.code,
			fmt.Sprintf("model %s spec %s %s %d is not a limit: use 0 to inherit, -1 for no limit, or a positive amount", modelID, spec.Name, field.key, field.value),
			map[string]any{"model": modelID, "spec": spec.Name, "value": field.value})
	}
	return nil
}
