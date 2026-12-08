package api

import "gpuworks.ai/gpuworks/internal/server/messages"

// ErrorActionNotAllowed refuses an action outside the caller's role ceiling
// for a reason other than the level, or refused by the action restrictions
// (ADR 0101 decisions 4 and 5; messages.ErrorActionNotAllowed): params action,
// and extension for an extension's action. A refusal by the level alone
// stays ErrorAdministratorRequired.
const ErrorActionNotAllowed = messages.ErrorActionNotAllowed
