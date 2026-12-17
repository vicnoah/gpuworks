package messages

// Installation layouts this release refuses rather than converts (ADR 0122).
const (
	// ErrorInstallationPredatesServerYAML: the installation at {dir} keeps
	// its settings the way installers before v26.11.0 did ({found}: its
	// install.json, or an environment variable of the unit those installers
	// wrote), outside every support window. This release no longer converts
	// that layout: upgrade it once with a v26.11 or v26.12 release, then run
	// this release. Nothing was changed. {fix} is the command that adopts it,
	// run with the gpuworks binary of a v26.11 or v26.12 package.
	ErrorInstallationPredatesServerYAML = "INSTALLATION_PREDATES_SERVER_YAML"
)

// InstallationLayoutCodes lists the installation layout codes, for the check
// that clients carry text for each.
func InstallationLayoutCodes() []string {
	return []string{ErrorInstallationPredatesServerYAML}
}
