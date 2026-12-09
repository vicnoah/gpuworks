package dto

// CountLimits is GET /api/v1/limits: every count limit in force on the
// caller's tenant (ADR 0102 decision 6), ordered by dimension then GPU
// model, with what the tenant holds of it now. Every figure is the
// server's: the console shows them and computes nothing. Empty when no
// limit is in force.
type CountLimits struct {
	Limits []CountLimit `json:"limits"`
}

// CountLimit is one limit and what its tenant holds of it, in the
// dimension's unit (cards, MiB, deployments).
type CountLimit struct {
	// Dimension is cards, gpu_memory_mib or deployments.
	Dimension string `json:"dimension"`
	// GPUModel narrows a cards limit to the cards of one GPU model (the
	// value of the system label gpuworks.ai/gpu-model); absent otherwise.
	GPUModel string `json:"gpu_model,omitempty"`
	// Level is the level that sets the limit: tenant.
	Level string `json:"level"`
	Limit int64  `json:"limit"`
	// Used is what the tenant holds: the last count, at most about a second
	// old, plus the launches let through since.
	Used int64 `json:"used"`
	// Available is what new work may still take under the limit, 0 when it
	// is reached or passed.
	Available int64 `json:"available"`
	// OverBy is what the tenant holds past a limit lowered below it, 0
	// otherwise: what runs keeps running, only new work is refused.
	OverBy int64 `json:"over_by"`
	// Notice is the code (and its params) the extension that set the limit
	// gives its refusals; absent when it gave none.
	Notice *CountLimitNotice `json:"notice,omitempty"`
}

// CountLimitNotice is a code an extension lists, rendered by the console
// from the extension's own text.
type CountLimitNotice struct {
	Code   string         `json:"code"`
	Params map[string]any `json:"params,omitempty"`
}

// TenantCountLimits is one tenant's count limits, a row of a read across
// tenants (Host.LimitsAcrossTenants).
type TenantCountLimits struct {
	TenantID uint         `json:"tenant_id"`
	Limits   []CountLimit `json:"limits"`
}
