package messages

// Server upgrade product errors: what a console upgrade refuses beyond the
// archive itself (api/errors.go holds the rest of the SERVER_UPGRADE_* family).
const (
	// ErrorServerEditionMismatch: the archive holds {release} of the
	// {release_edition} edition, and this server runs the {edition} edition.
	// The console never switches editions; `gpuworks upgrade --archive
	// <file> --allow-edition-change` on the server host does.
	ErrorServerEditionMismatch = "SERVER_EDITION_MISMATCH"
	// ErrorServerUpgradeConsoleProtocolTooOld: {release} does not speak
	// console upgrade protocol {required}, which this database needs (1 to
	// confirm or roll back its own start; 2 over a single member's replicated
	// database, whose snapshot the first start completes; docs/adr/0108).
	// Nothing was changed; `gpuworks upgrade --archive <file>` on the server
	// host installs it.
	ErrorServerUpgradeConsoleProtocolTooOld = "SERVER_UPGRADE_CONSOLE_PROTOCOL_TOO_OLD"
)
