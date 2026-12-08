package messages

// ErrorActionNotAllowed refuses an action ({action}, and {extension} for an
// extension's action) outside the caller's role ceiling for a reason other
// than the level, or refused by the action restrictions extensions push
// (ADR 0101 decisions 4 and 5). A refusal by the level alone is
// ADMINISTRATOR_REQUIRED. The management API, extension routes and the /v1
// batch routes answer it alike.
const ErrorActionNotAllowed = "ACTION_NOT_ALLOWED"
