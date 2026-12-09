package messages

const (
	// ErrorLimitExceeded: a write would take the caller's tenant past a
	// count limit an extension pushed (ADR 0102 decision 3): params
	// dimension, gpu_model (a cards limit of one model), level, limit,
	// used, asked and notice (the pusher's code and its params, when it
	// pushed one).
	ErrorLimitExceeded = "LIMIT_EXCEEDED"
)

// ErrorCountLimitsNotRead: a count limit came into force and what the
// tenants hold has not been counted yet (GET /api/v1/limits); it is,
// within about a second, so the read is tried again after Retry-After.
const ErrorCountLimitsNotRead = "COUNT_LIMITS_NOT_READ"

// ErrorHostReadCallerRequired: a module asked the Host for a read bounded
// by the caller of a request (ADR 0094 decision 9.4) from a context that
// serves no request: params read (what it asked for). A module's own work
// reads across tenants with the method named ...AcrossTenants.
const ErrorHostReadCallerRequired = "HOST_READ_CALLER_REQUIRED"
