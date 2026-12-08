package selfinstall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrClusterMember reports a command that acts on one server being run on an
// installation that is a member of a control-plane cluster.
var ErrClusterMember = errors.New("this installation is a control-plane cluster member")

// ClusterMember reports whether dataDir belongs to a control-plane cluster
// member: it holds the cluster's enrollment configuration, an unfinished
// join, or a database with a second member. It reads marker files only, so a
// build without the cluster runtime answers the same for such a directory.
func ClusterMember(dataDir string) (bool, error) {
	if dataDir == "" {
		return false, nil
	}
	if _, err := os.Lstat(filepath.Join(dataDir, "cluster-enrollment", "config.json")); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	single, err := ordinarySingleMemberDatabase(filepath.Join(dataDir, "gpuworks.db"))
	if err != nil {
		return false, err
	}
	return !single, nil
}

// refuseClusterMember stops command before it changes anything when the
// installation is a cluster member. A member is run by the cluster's own
// service unit together with its database process, and the cluster's members
// have to stay on one release; these commands know neither.
func (i *Installer) refuseClusterMember(command string) error {
	member, err := ClusterMember(i.layout.DataDir)
	if err != nil {
		return fmt.Errorf("cannot tell whether %s is a control-plane cluster member: %w", i.layout.Dir, err)
	}
	if !member {
		return nil
	}
	if command == "uninstall" {
		return fmt.Errorf("%w (%s): `gpuworks uninstall` removes one server only, and removing a member changes the cluster's membership; nothing was changed.\n"+
			"A host where a join failed (a leftover gpuworks.db.join or cluster-enrollment/config.json) counts as a member too. To remove this installation by hand:\n"+
			"  1. Stop and disable the unit that runs %s: a member's is gpuworks-cluster-<first 16 hex characters of the SHA-256 of the installation directory's absolute path>.service; a host whose join failed may still use gpuworks.service.\n"+
			"  2. Delete that unit file and its .d directory, then run `systemctl daemon-reload`.\n"+
			"  3. Delete the installation directory, and the data and log directories server.yaml names outside it.\n"+
			"While this host is still a voting member, the cluster keeps its majority without it, but loses it at the next failure until the membership is changed (reference/cli#gpuworks-uninstall)",
			ErrClusterMember, i.layout.DataDir, i.layout.Dir)
	}
	return fmt.Errorf("%w (%s): `gpuworks %s` acts on one server only, and does not know the member's own service unit, its database process or the other members; nothing was changed. Upgrade a cluster with `gpuworks cluster upgrade` from the machine it was installed from; restart or stop a member through its own service unit (explanation/control-plane-cluster)",
		ErrClusterMember, i.layout.DataDir, command)
}
