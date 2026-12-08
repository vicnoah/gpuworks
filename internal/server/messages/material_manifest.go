package messages

// Control-plane cluster material: why a member refused to confirm a source's
// published manifest (ADR 0095 decision 6). The receiver sends the code in the
// X-Gpuworks-Material-Manifest-Refusal header of its 503; the sender adds the
// parameters it already knows: {member}, {source}, {digest} and {action}
// (verify, materialize or installed).
const (
	// ErrorMaterialManifestNotReceived: {member} never received {source}'s
	// published manifest {digest}: it has no index row for the manifest, or
	// for a file the manifest lists and nothing at that file's path.
	ErrorMaterialManifestNotReceived = "MATERIAL_MANIFEST_NOT_RECEIVED"
	// ErrorMaterialManifestNotCurrent: {member} cannot confirm {source}'s
	// published manifest {digest} for another reason: received bytes are
	// missing or different, the master secret differs, the pointer or the
	// membership does not match, or the data directory is unusable.
	ErrorMaterialManifestNotCurrent = "MATERIAL_MANIFEST_NOT_CURRENT"
	// ErrorMaterialManifestInterrupted: {member}'s check stopped before a
	// verdict (not started, no grant, lost database or stream). The sender
	// treats the member as unreachable.
	ErrorMaterialManifestInterrupted = "MATERIAL_MANIFEST_INTERRUPTED"
	// ErrorMaterialManifestReferencesNotPortable: a database reference to
	// {source}'s material on {member} does not resolve to a managed path.
	ErrorMaterialManifestReferencesNotPortable = "MATERIAL_MANIFEST_REFERENCES_NOT_PORTABLE"
	// ErrorMaterialManifestInstallFailed: {member} could not install the
	// consumer paths of {source}'s manifest {digest}.
	ErrorMaterialManifestInstallFailed = "MATERIAL_MANIFEST_INSTALL_FAILED"
	// ErrorMaterialManifestNotInstalled: {member}'s consumer paths do not hold
	// the bytes of {source}'s manifest {digest}.
	ErrorMaterialManifestNotInstalled = "MATERIAL_MANIFEST_NOT_INSTALLED"
	// ErrorMaterialManifestChangedDuringCheck: what {member} checked for
	// {action} changed before it could answer.
	ErrorMaterialManifestChangedDuringCheck = "MATERIAL_MANIFEST_CHANGED_DURING_CHECK"
)
