package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/hostidentity"
	"gpuworks.ai/gpuworks/internal/server/selfinstall"
)

// hostIdentityDropIn names the systemd drop-in the core install hook writes.
const hostIdentityDropIn = "host-identity"

// legacyHostIdentityExecutable is the copy of the server binary an earlier
// release published beside the drop-in for its root step to run. The hook
// removes it on install, upgrade and uninstall.
const legacyHostIdentityExecutable = "host-identity-exec"

// installTool is coreutils install(1), which makes the directories and the
// copies. /usr/bin/install is where every distribution the server installs
// on under systemd ships it (Debian and Ubuntu, the RHEL family, openEuler,
// Kylin, UOS and SUSE; on a merged /usr /bin/install is the same file), as
// the unit's own ExecStartPre relies on /usr/bin/test. install copies what
// reading the source returns, not the size a sysfs file reports (4096), and
// gives the copy its owner and mode itself.
const installTool = "/usr/bin/install"

// removeTool is rm(1), which clears the copy directory before it is made
// afresh. Unlike install, rm is at /bin/rm on every one of those systems:
// one without a merged /usr (Debian 11 and Ubuntu installed before it,
// Alpine's busybox) has no /usr/bin/rm, and on a merged /usr /bin is a
// link to /usr/bin.
const removeTool = "/bin/rm"

// hostIdentityHook is the core install hook: a drop-in for the server's
// systemd unit whose root steps copy the files the kernel lets only root
// read into the unit's own copy directory (hostidentity.CopyDirOf) with
// install(1) before every start, and tell the server that directory, so
// the service account reads them (hostidentity.Load). Root runs only
// system tools (install and rm), on fixed paths, never a program the
// service account could change (docs/adr/0092-host-identity-root-steps-run-system-tools.md).
// Install also removes the protected copy of the server binary an earlier
// release's drop-in ran; uninstall removes the drop-in and that copy. The
// runtime copies stay on /run until a reboot clears it: only root and the
// unit's group may read them, and the unit's next start makes them
// afresh. Without a systemd unit directory (selfinstall clears it unless
// systemd supervises the service), or off Linux, it does nothing.
type hostIdentityHook struct{}

var (
	_ selfinstall.InstallHook = hostIdentityHook{}
	_ selfinstall.DropInOwner = hostIdentityHook{}
)

// DropIns is the one drop-in the hook writes, under the same name in every
// release since the first, so uninstall recognises it
// (docs/adr/0113-uninstall-removes-product-drop-ins.md).
func (hostIdentityHook) DropIns() []string { return []string{hostIdentityDropIn} }

// hostIdentityHookApplies is whether the hook acts for layout on this
// system.
func hostIdentityHookApplies(layout selfinstall.Layout) bool {
	return layout.UnitDir != "" && hostIdentityGOOS == "linux"
}

// hostIdentityGOOS is runtime.GOOS; tests set it.
var hostIdentityGOOS = runtime.GOOS

func (hostIdentityHook) Install(ctx context.Context, run selfinstall.Runner, layout selfinstall.Layout, serviceUser string) error {
	if !hostIdentityHookApplies(layout) {
		return nil
	}
	content, err := hostIdentityDropInContent(serviceGroupOf(serviceUser))
	if err != nil {
		return err
	}
	// The new drop-in replaces the one that ran the legacy copy before the
	// copy goes, so no reload sees a drop-in naming a missing program.
	if err := selfinstall.WriteDropIn(ctx, run, layout, hostIdentityHook{}, hostIdentityDropIn, content); err != nil {
		return err
	}
	return removeLegacyHostIdentityExecutable(ctx, run, layout)
}

func (hostIdentityHook) Uninstall(ctx context.Context, run selfinstall.Runner, layout selfinstall.Layout) error {
	if !hostIdentityHookApplies(layout) {
		return nil
	}
	if err := selfinstall.RemoveDropIn(ctx, run, layout, hostIdentityDropIn); err != nil {
		return err
	}
	return removeLegacyHostIdentityExecutable(ctx, run, layout)
}

// removeLegacyHostIdentityExecutable deletes the earlier release's
// protected copy beside the drop-in; a missing one is not an error.
func removeLegacyHostIdentityExecutable(ctx context.Context, run selfinstall.Runner, layout selfinstall.Layout) error {
	path := filepath.Join(filepath.Dir(layout.DropInPath(hostIdentityDropIn)), legacyHostIdentityExecutable)
	return run.Run(ctx, selfinstall.Command{Path: "rm", Args: []string{"-f", "--", path}, Sudo: true})
}

// serviceGroupOf is the group the unit runs a service account under
// (selfinstall.DefaultCredentialGroup); root and the detached mode need
// none.
func serviceGroupOf(serviceUser string) string {
	if serviceUser == "" || serviceUser == "root" {
		return ""
	}
	return selfinstall.DefaultCredentialGroup
}

// hostIdentityUnit is the one unit the drop-in is rendered for: the core's
// own service, which is not a template.
const hostIdentityUnit = selfinstall.ServiceName + ".service"

// unitCopyDir is that unit's copy directory, its name written out when the
// drop-in is rendered rather than left to a systemd specifier: nothing in
// the drop-in is for systemd to expand or unescape, so no systemd version's
// order of specifier expansion and unescaping can make the directory the
// steps make differ from the one Environment= names. It is one path element
// in RunDir, as hostidentity.CopyDirFrom takes it.
var unitCopyDir = hostidentity.CopyDirOf(hostIdentityUnit)

// hostIdentityDropInContent is the drop-in whose copies group may read;
// empty is root's group. It sets hostidentity.CopyDirEnv to the unit's own
// copy directory (unitCopyDir), and each unit removes and makes only that
// one, so units with other groups, or starting at the same time, leave
// each other's copies alone. Every step is a system tool run as root
// ("+"), and "-" lets the server start when one fails, as it does for a
// source this hardware lacks. RunDir is made, or made again, root's with
// mode 0755 (so the group can reach the copies and only root can add,
// rename or remove anything in it, whatever the unit's UMask=); then
// whatever is at the copy directory is removed without following it (a
// link, or a directory another account once owned with files it put
// there), and the copy directory is made afresh
// the same way; then one copy per root-only file, owned by root and group
// with mode 0440. Every word is quoted as the unit's own ExecStart is
// (selfinstall.SystemdCommandLine), which leaves the fixed paths as they
// are; a group with a line break, or a "$" systemd would expand, is
// refused.
func hostIdentityDropInContent(group string) (string, error) {
	if group == "" {
		group = "root"
	}
	if strings.ContainsAny(group, "\r\n$") {
		return "", fmt.Errorf("host identity drop-in: group %q holds characters a unit file would reinterpret", group)
	}
	var b strings.Builder
	b.WriteString("# Written by gpuworks install: copies the host identity files only root may read.\n[Service]\n")
	b.WriteString("Environment=" + hostidentity.CopyDirEnv + "=" + unitCopyDir + "\n")
	step := func(argv ...string) {
		b.WriteString("ExecStartPre=-+" + selfinstall.SystemdCommandLine(argv) + "\n")
	}
	step(installTool, "-d", "-m", "0755", "-o", "root", "-g", "root", hostidentity.RunDir)
	step(removeTool, "-rf", unitCopyDir)
	step(installTool, "-d", "-m", "0755", "-o", "root", "-g", "root", unitCopyDir)
	for _, f := range hostidentity.RootOnlyFiles() {
		step(installTool, "-m", "0440", "-o", "root", "-g", group, f.Source, unitCopyDir+"/"+f.Name)
	}
	return b.String(), nil
}
