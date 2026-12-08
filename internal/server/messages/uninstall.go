package messages

// Uninstall checklist: why the server.database item of `gpuworks uninstall`
// is unknown, so that `--json` readers need not parse its summary
// (docs/adr/0107). The item's details carry the error; none of them takes
// params.
const (
	// ErrorUninstallDatabaseInUse: a running server (or another gpuworks
	// process) holds the replicated database; stop it first, or retain
	// resources explicitly.
	ErrorUninstallDatabaseInUse = "UNINSTALL_DATABASE_IN_USE"
	// ErrorUninstallDatabaseNeedsClusterRuntime: the database is replicated and
	// this build has no cluster runtime to read it; run the installed
	// binary.
	ErrorUninstallDatabaseNeedsClusterRuntime = "UNINSTALL_DATABASE_NEEDS_CLUSTER_RUNTIME"
	// ErrorUninstallDatabaseNotRead: the replicated database could not be read
	// for another reason, given in the details.
	ErrorUninstallDatabaseNotRead = "UNINSTALL_DATABASE_NOT_READ"
)

// UninstallDatabaseCodes lists the uninstall checklist codes, for the check
// that clients carry text for each.
func UninstallDatabaseCodes() []string {
	return []string{ErrorUninstallDatabaseInUse, ErrorUninstallDatabaseNeedsClusterRuntime, ErrorUninstallDatabaseNotRead}
}
