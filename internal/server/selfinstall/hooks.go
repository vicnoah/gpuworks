package selfinstall

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// InstallHook is a host step a separately built server adds to install,
// upgrade and uninstall: a udev rule and a group for a device the service must
// open, or a file only root can produce that the service later reads. A
// community build has none.
//
// The hooks run in the order given (Installer.WithHooks):
//
//   - install runs every Install once the service account exists and
//     server.yaml is written, before the service definition is written and
//     the service is started. A failure stops the install there; the hooks
//     before it are not undone, and running install again repeats them.
//   - upgrade writes a systemd unit again before it stops the service (its
//     SupplementaryGroups), then runs every Install again once the service
//     is stopped and the snapshot is taken, before the new binary is put in
//     place, so a step this release changed is applied before it starts and
//     a file a hook replaces (the database helper) is in the snapshot. A
//     failure rolls the upgrade back from the snapshot: the previous binary
//     and what the hooks replaced come back, and the previous version
//     starts. These are the hooks of the binary running the upgrade, not of
//     the release it installs (docs/adr/0108 decision 2, amended
//     2026-12-04).
//   - uninstall runs every Uninstall in reverse order once the service is
//     stopped and its definition removed, before any file is deleted. A
//     failure stops the uninstall; running it again repeats them.
//
// A hook that writes a drop-in for the server's unit (WriteDropIn) follows
// two rules (docs/adr/0113-uninstall-removes-product-drop-ins.md): it
// declares every name it writes (DropInOwner), or WriteDropIn refuses and
// install fails; and the content stays within CheckDropInContent's
// allowlist. Uninstall then recognises the drop-in as the product's and
// removes it once the unit is gone, before the hooks run; any drop-in it
// does not recognise refuses the uninstall.
//
// So both methods must be idempotent. They act on the host through run, which
// escalates a Command with Sudo, and must not assume they run as root.
// serviceUser is the account the service runs as; it is empty when the
// service runs as whoever starts it (the detached mode). layout.UnitDir is
// empty unless the service runs under systemd, so a hook that writes beside
// the unit (WriteDropIn) does nothing for a detached or launchd install.
type InstallHook interface {
	Install(ctx context.Context, run Runner, layout Layout, serviceUser string) error
	Uninstall(ctx context.Context, run Runner, layout Layout) error
}

// ServiceGroups is implemented by an InstallHook whose steps need the
// service account in extra groups (a device group it created). Under systemd
// they are the unit's SupplementaryGroups=, so nothing changes the account
// itself; the hook's Install creates the groups before the unit is started.
type ServiceGroups interface {
	ServiceGroups() []string
}

// standaloneDropIns is the single server's set of product drop-in names:
// those the installer's hooks declare (DropInOwner), each once, in order.
func (i *Installer) standaloneDropIns() []string {
	var out []string
	for _, hook := range i.hooks {
		owner, ok := hook.(DropInOwner)
		if !ok {
			continue
		}
		for _, name := range owner.DropIns() {
			if dropInName.MatchString(name) && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// WithHooks sets the install hooks the installer runs (see InstallHook).
func (i *Installer) WithHooks(hooks ...InstallHook) *Installer {
	i.hooks = append([]InstallHook(nil), hooks...)
	return i
}

// hookLayout is the layout the hooks see for an installation in mode: the
// installer's, with UnitDir cleared unless systemd supervises the service.
func (i *Installer) hookLayout(mode string) Layout {
	layout := i.layout
	if mode != ModeSystemd {
		layout.UnitDir = ""
	}
	return layout
}

// runInstallHooks runs every hook's Install in order, stopping at the first
// failure.
func (i *Installer) runInstallHooks(ctx context.Context, mode, serviceUser string) error {
	layout := i.hookLayout(mode)
	for n, hook := range i.hooks {
		if err := hook.Install(ctx, i.deps.Run, layout, serviceUser); err != nil {
			return fmt.Errorf("install step %d (%T): %w", n+1, hook, err)
		}
	}
	return nil
}

// runUninstallHooks runs every hook's Uninstall in reverse order, stopping at
// the first failure.
func (i *Installer) runUninstallHooks(ctx context.Context, mode string) error {
	layout := i.hookLayout(mode)
	for n := len(i.hooks) - 1; n >= 0; n-- {
		if err := i.hooks[n].Uninstall(ctx, i.deps.Run, layout); err != nil {
			return fmt.Errorf("undo install step %d (%T): %w", n+1, i.hooks[n], err)
		}
	}
	return nil
}

// rewriteUnitForHooks is upgrade's first part, before the service stops: the
// systemd unit rendered again so its groups match the hooks, and systemd
// reloaded, so the stop already acts on today's unit (KillMode=mixed, ADR
// 0112). The server's own build always has a hook (the host identity
// drop-in), so a CLI upgrade under systemd always renders the unit again and
// replaces any hand edit to it (an override belongs in a drop-in of its
// own). An installer without hooks does nothing here.
func (i *Installer) rewriteUnitForHooks(ctx context.Context, svc Service) error {
	if len(i.hooks) == 0 || svc.Mode != ModeSystemd {
		return nil
	}
	return svc.InstallUnit(ctx)
}

// reapplyInstallHooks is upgrade's second part, once the snapshot is taken:
// the hooks again, which may replace installed files (the database helper
// beside the binary), so a rollback puts back what they replaced; then
// systemd reloaded, which makes a drop-in a hook wrote take effect at the
// restart, and the tree handed back to the service account. An installer
// without hooks does nothing here (docs/adr/0108 decision 2, amended
// 2026-12-04).
func (i *Installer) reapplyInstallHooks(ctx context.Context, svc Service) error {
	if len(i.hooks) == 0 {
		return nil
	}
	if err := i.runInstallHooks(ctx, svc.Mode, svc.Cfg.ServiceUser); err != nil {
		return err
	}
	if svc.Mode == ModeSystemd {
		if err := i.deps.Run.Run(ctx, Command{Path: "systemctl", Args: []string{"daemon-reload"}, Sudo: true}); err != nil {
			return err
		}
	}
	return i.chownTree(ctx, svc.Cfg.ServiceUser)
}

// supplementaryGroups is the groups the hooks ask for, each once, in order.
func (i *Installer) supplementaryGroups() []string {
	var out []string
	seen := map[string]bool{}
	for _, hook := range i.hooks {
		grouper, ok := hook.(ServiceGroups)
		if !ok {
			continue
		}
		for _, group := range grouper.ServiceGroups() {
			if group = strings.TrimSpace(group); group != "" && !seen[group] {
				seen[group] = true
				out = append(out, group)
			}
		}
	}
	return out
}

var dropInName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// DropInPath is where the systemd drop-in name for the server's unit lives:
// <unit dir>/gpuworks.service.d/<name>.conf.
func (l Layout) DropInPath(name string) string {
	return filepath.Join(l.UnitDir, ServiceName+".service.d", name+".conf")
}

// WriteDropIn writes the systemd drop-in name (lowercase letters, digits, "-"
// and "_") for the server's unit through run, escalating as needed. systemd
// reads it at the next daemon-reload: install does one when it writes the
// unit after the hooks, and upgrade one right after the hooks. Without a
// UnitDir (the service is not under systemd) it does nothing.
//
// A step a drop-in has systemd run as root (ExecStartPre=+...) runs only a
// system tool on fixed paths, as the core's host identity drop-in does
// (docs/adr/0092-host-identity-root-steps-run-system-tools.md): never
// Layout.Binary(), which in a dedicated install directory belongs to the
// service account, so it could rewrite it and have it run as root at the
// next start, nor any other program or path the service account can change.
//
// owner is the writer: name must be one of its DropIns, and the content must
// pass CheckDropInContent, or WriteDropIn refuses and runs nothing, so a hook
// that forgot to declare a name fails at install rather than leaving a file
// that makes uninstall refuse
// (docs/adr/0113-uninstall-removes-product-drop-ins.md).
func WriteDropIn(ctx context.Context, run Runner, layout Layout, owner DropInOwner, name, content string) error {
	if !dropInName.MatchString(name) {
		return fmt.Errorf("drop-in name %q must be lowercase letters, digits, - and _", name)
	}
	if owner == nil || !slices.Contains(owner.DropIns(), name) {
		return fmt.Errorf("drop-in %q is not among the names its writer declares (DropInOwner); uninstall would refuse it", name)
	}
	if err := CheckDropInContent(content); err != nil {
		return fmt.Errorf("drop-in %s: %w", name, err)
	}
	if layout.UnitDir == "" {
		return nil
	}
	path := layout.DropInPath(name)
	if err := run.Run(ctx, Command{Path: "mkdir", Args: []string{"-p", filepath.Dir(path)}, Sudo: true}); err != nil {
		return err
	}
	if err := run.Run(ctx, Command{Path: "tee", Args: []string{path}, Sudo: true, Stdin: strings.NewReader(content), Stdout: io.Discard}); err != nil {
		return err
	}
	return run.Run(ctx, Command{Path: "chmod", Args: []string{"0644", path}, Sudo: true})
}

// RemoveDropIn deletes the drop-in name; a missing one is not an error.
// Without a UnitDir it does nothing.
func RemoveDropIn(ctx context.Context, run Runner, layout Layout, name string) error {
	if !dropInName.MatchString(name) {
		return fmt.Errorf("drop-in name %q must be lowercase letters, digits, - and _", name)
	}
	if layout.UnitDir == "" {
		return nil
	}
	return run.Run(ctx, Command{Path: "rm", Args: []string{"-f", layout.DropInPath(name)}, Sudo: true})
}
