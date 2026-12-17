package messages

// Server upgrade product errors: what a console upgrade refuses beyond the
// archive itself (api/errors.go holds the rest of the SERVER_UPGRADE_* family).
const (
	// ErrorServerEditionMismatch: the archive holds {release} of the
	// {release_edition} edition, and this server runs the {edition} edition.
	// The console never switches editions; the release package's own
	// `gpuworks install --dir` on the server host does (ADR 0093).
	ErrorServerEditionMismatch = "SERVER_EDITION_MISMATCH"
	// ErrorServerUpgradeConsoleProtocolTooOld: {release} does not speak
	// console upgrade protocol {required}, which this database needs (1 to
	// confirm or roll back its own start; 2 over a single member's replicated
	// database, whose snapshot the first start completes; docs/adr/0108).
	// Nothing was changed; `gpuworks upgrade --archive <file>` on the server
	// host installs it.
	ErrorServerUpgradeConsoleProtocolTooOld = "SERVER_UPGRADE_CONSOLE_PROTOCOL_TOO_OLD"
	// ErrorServerUpgradeStartPreflightFailed: {release}, started once with
	// this server's arguments and configuration before the upgrade, did not
	// get to its start guard ({detail}: its exit and what it printed). It
	// would not have come up; nothing was changed and this server keeps
	// running (docs/adr/0040 amendment 2026-12-09).
	ErrorServerUpgradeStartPreflightFailed = "SERVER_UPGRADE_START_PREFLIGHT_FAILED"
)
