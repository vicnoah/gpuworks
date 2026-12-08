package selfinstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// uninstallDropIns is what uninstall does with the server unit's own drop-in
// directory (<unit dir>/gpuworks.service.d/) for an installation in mode:
// the product's drop-ins it removes, and the other .conf files it keeps
// (docs/adr/0113-uninstall-removes-product-drop-ins.md).
//
// Under systemd the unit is this installation's, and validateUninstall has
// already refused any other .conf (decision 3): every .conf there is one to
// remove. Otherwise it is a retry after an uninstall that removed the unit
// but not yet its drop-ins, recognised only when the unit file is absent and
// systemd answers that the unit is not-found (decision 9): the product-named
// drop-ins within the allowlist go, any other is kept. A unit file present
// (another installation's, say), a systemctl that cannot answer or answers
// anything else, or no systemd at all, leaves the directory alone.
func (i *Installer) uninstallDropIns(ctx context.Context, mode string) (dropInPlan, error) {
	if i.layout.UnitDir == "" {
		return dropInPlan{}, nil
	}
	names := i.standaloneDropIns()
	if mode == ModeSystemd {
		remove, refused, err := unitDropIns(i.layout.UnitPath(), names, i.systemdSearchPaths)
		if err != nil {
			return dropInPlan{}, err
		}
		if len(refused) > 0 {
			return dropInPlan{}, fmt.Errorf("%w: %s; inspect them before uninstalling", ErrServiceOverrides, strings.Join(refused, ", "))
		}
		return dropInPlan{Remove: remove, Owned: true}, nil
	}
	if _, err := os.Lstat(i.layout.UnitPath()); !errors.Is(err, os.ErrNotExist) {
		return dropInPlan{}, nil
	}
	dir := unitDropInDir(i.layout.UnitPath())
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return dropInPlan{}, nil
	}
	if err != nil {
		return dropInPlan{}, fmt.Errorf("inspect %s: %w", dir, err)
	}
	if !info.IsDir() {
		return dropInPlan{}, nil
	}
	if !i.deps.systemdRunning() || i.unitLoadState(ctx) != "not-found" {
		return dropInPlan{}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return dropInPlan{}, err
	}
	plan := dropInPlan{Owned: true}
	for _, entry := range entries {
		file := entry.Name()
		if !strings.HasSuffix(file, ".conf") || strings.HasPrefix(file, ".") {
			continue
		}
		path := filepath.Join(dir, file)
		if slices.Contains(names, strings.TrimSuffix(file, ".conf")) && checkProductDropIn(path) == nil {
			plan.Remove = append(plan.Remove, path)
		} else {
			plan.Keep = append(plan.Keep, path)
		}
	}
	return plan, nil
}

// dropInPlan is what uninstall does in the unit's own drop-in directory.
type dropInPlan struct {
	// Remove are the product's drop-ins, Keep every other .conf there.
	Remove, Keep []string
	// Owned is whether this uninstall may remove the directory once it is
	// empty: the unit is this installation's, or the retry conditions hold.
	Owned bool
}

// sameDropInPlan reports whether a plan re-read after confirmation is the
// one the operator confirmed.
func sameDropInPlan(a, b dropInPlan) bool {
	return a.Owned == b.Owned && slices.Equal(a.Remove, b.Remove) && slices.Equal(a.Keep, b.Keep)
}

// unitLoadState is systemd's LoadState of the server's unit, "" when
// systemctl does not answer with one.
func (i *Installer) unitLoadState(ctx context.Context) string {
	if i.deps.Run == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := i.deps.Run.Output(ctx, Command{Path: "systemctl", Args: []string{"show", "-p", "LoadState", ServiceName}})
	if err != nil {
		return ""
	}
	state, ok := strings.CutPrefix(strings.TrimSpace(out), "LoadState=")
	if !ok || strings.ContainsAny(state, "\n=") {
		return ""
	}
	return state
}

// removeProductDropIns deletes the confirmed product drop-ins one by one,
// confirming each is gone, and adds each to the report. A missing one is not
// an error (rm -f).
func (i *Installer) removeProductDropIns(ctx context.Context, paths []string, report *UninstallReport) error {
	for _, path := range paths {
		if err := i.deps.Run.Run(ctx, Command{Path: "rm", Args: []string{"-f", path}, Sudo: true}); err != nil {
			return fmt.Errorf("remove drop-in %s: %w", path, err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("could not confirm removal of drop-in %s", path)
		}
		report.Removed = append(report.Removed, path)
		i.io.Say("removed: %s", path)
	}
	return nil
}

// removeEmptyDropInDir deletes the unit's own drop-in directory once the
// drop-ins and the hooks' files (an earlier release's host-identity-exec)
// are gone; a directory that still holds anything is kept and reported.
func (i *Installer) removeEmptyDropInDir(ctx context.Context, plan dropInPlan, report *UninstallReport) error {
	if i.layout.UnitDir == "" || !plan.Owned {
		return nil
	}
	dir := unitDropInDir(i.layout.UnitPath())
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		report.Kept = append(report.Kept, dir)
		return nil
	}
	if err := i.deps.Run.Run(ctx, Command{Path: "rmdir", Args: []string{dir}, Sudo: true}); err != nil {
		return fmt.Errorf("remove drop-in directory %s: %w", dir, err)
	}
	report.Removed = append(report.Removed, dir)
	i.io.Say("removed: %s", dir)
	return nil
}
