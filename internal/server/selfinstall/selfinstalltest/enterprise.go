package selfinstalltest

import "strings"

// EnterpriseLicenseDropInName is the drop-in the enterprise edition's
// license hook writes beside the single server's unit, and its cluster
// commands beside each member's.
const EnterpriseLicenseDropInName = "license-host-identity"

// EnterpriseLicenseDropIn is license-host-identity.conf exactly as the
// enterprise edition writes it since 2026-12-02 (gpuworks-ee master; the
// source files below are unchanged since d0731ef), for a unit whose copies
// group may read:
// server/license/hostidentity.go renderHostIdentityDropIn with the paths of
// license/requestcode/hostcopies.go (RunDir, CopyDirOf) and
// license/requestcode/fingerprint.go (the two sources). The single server's
// group is gpuworks, or root for a service run as root; a member's is its
// account's primary group. The unit's copy directory is named with %n, the
// one specifier a product drop-in's Environment= may carry.
func EnterpriseLicenseDropIn(group string) string {
	const copyDir = "/run/gpuworks-ee/host-identity.%n"
	var b strings.Builder
	b.WriteString("# Written by gpuworks-ee install: copies the host fingerprint files only root may read.\n[Service]\n")
	b.WriteString("Environment=GPUWORKS_EE_HOST_IDENTITY_DIR=" + copyDir + "\n")
	b.WriteString("ExecStartPre=-+/usr/bin/install -d -m 0755 -o root -g root /run/gpuworks-ee\n")
	b.WriteString("ExecStartPre=-+/bin/rm -rf " + copyDir + "\n")
	b.WriteString("ExecStartPre=-+/usr/bin/install -d -m 0755 -o root -g root " + copyDir + "\n")
	for _, source := range []struct{ path, name string }{
		{"/sys/class/dmi/id/product_uuid", "product_uuid"},
		{"/sys/class/dmi/id/board_serial", "board_serial"},
	} {
		b.WriteString("ExecStartPre=-+/usr/bin/install -m 0440 -o root -g " + group + " " + source.path + " " + copyDir + "/" + source.name + "\n")
	}
	return b.String()
}

// EnterpriseLicenseDropInBeforeSystemTools is license-host-identity.conf as
// the enterprise edition wrote it before d0731ef: one root step running the
// installed server binary (gpuworks-ee d0731ef^,
// server/license/hostidentity.go HostIdentityDropIn(binary, serviceUser),
// with license/requestcode/fingerprint.go DefaultIdentityFile). owner is
// the service account; that function left out --owner only for an empty
// account, and wrote --owner root for root, which the allowlist reads the
// same way.
func EnterpriseLicenseDropInBeforeSystemTools(binary, owner string) string {
	line := "ExecStartPre=+" + binary + " license-host-identity --write /run/gpuworks-ee/host-identity.json"
	if owner != "" {
		line += " --owner " + owner
	}
	return "# Written by gpuworks-ee install: reads the host fingerprint the service account cannot.\n[Service]\n" + line + "\n"
}
