package selfinstall

import (
	"fmt"
	"strings"
)

// CheckUninstallServiceOverrides refuses ownership based on a base unit when a
// drop-in can change its effective command. names are the drop-in names the
// product writes for this unit (the single server's set, from the install
// hooks' DropInOwner; a cluster member's, from the cluster commands; none for
// a unit the product writes no drop-in for): a file in the unit's own
// directory (<unit>.d beside it) with one of those names, whose content
// CheckDropInContent accepts, is the product's and not an override. Every
// other .conf in any search path or prefix directory refuses, a same-named
// file elsewhere included, and the error lists each one by path
// (docs/adr/0113-uninstall-removes-product-drop-ins.md). Explicit searchDirs
// support isolated filesystem fixtures; callers normally pass none, which is
// systemd's standard system paths.
func CheckUninstallServiceOverrides(unitPath string, names []string, searchDirs ...string) error {
	_, refused, err := unitDropIns(unitPath, names, searchDirs)
	if err != nil {
		return err
	}
	if len(refused) > 0 {
		return fmt.Errorf("%w: %s; inspect them before uninstalling", ErrServiceOverrides, strings.Join(refused, ", "))
	}
	return nil
}
