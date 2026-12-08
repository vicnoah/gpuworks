package storagemount

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// An agent in a pod runs mount on its node (Options.Runner enters the node's
// mount namespace, where instance pods find the storage) but creates the
// mount point, reads the mount table and reads and writes the storage in its
// own. The two agree only on a directory the pod mounts from the node with
// propagation in both directions. Anywhere else the node would mount where
// the agent cannot see it: the agent would report its own empty directory as
// the storage and mount again on every pass. With Options.NodeRoot set,
// reconcileNFS therefore mounts only on a directory both namespaces share,
// and takes a mount it made but cannot see off again.

// NodeMount is the command runner and the node root the manager mounts
// with; root is "" for an agent in its node's own namespace.
func (m *Manager) NodeMount() (run Runner, root string) { return m.o.Runner, m.o.NodeRoot }

// sharedWithNode reports whether dir, which exists for the agent, is the
// same directory on the node. key is the call key of the storage it is
// checked for (Manager.call).
func (m *Manager) sharedWithNode(ctx context.Context, key, dir string) (bool, error) {
	var same bool
	err := m.call(ctx, key, func() error {
		own, err := os.Stat(dir)
		if err != nil {
			return err
		}
		node, err := os.Stat(filepath.Join(m.o.NodeRoot, dir))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		same = os.SameFile(own, node)
		return nil
	})
	if err != nil {
		return false, err // same may still be written by a stuck call
	}
	return same, nil
}

// notSharedMessage is the message of a mount point the agent does not share
// with its node.
func notSharedMessage(path string) string {
	return fmt.Sprintf("%s is not a directory the agent shares with its node: "+
		"the node would mount the export where the agent cannot read it", path)
}

// unseenOnNode reads the node's mount table for a mount on path. A reason
// comes back when it cannot be read (other) or the node has a mount there
// (not_shared_with_node, with the mount found and the table it is in); ""
// when the node has none. It changes nothing.
func (m *Manager) unseenOnNode(path string) (reason, msg string, e MountEntry, entries []MountEntry) {
	entries, err := readMountsAt(m.o.NodeMountinfoPath)
	if err != nil {
		return ReasonOther, "cannot read the node's mountinfo: " + err.Error(), MountEntry{}, nil
	}
	e, ok := FindMount(entries, path)
	if !ok {
		return "", "", MountEntry{}, entries
	}
	return ReasonNotSharedWithNode, fmt.Sprintf("%s is mounted on the node from %s, but the agent does not see that mount", path, e.Source), e, entries
}

// unseenNodeMount answers for a storage whose mount point the node has a
// mount on that the agent's own mount table lacks; stop is false when the
// node has none. Mounting again would stack one more mount on the node, so
// nothing is mounted; the mounts this agent made there are taken off.
func (m *Manager) unseenNodeMount(ctx context.Context, sp Spec, st Status) (failed Status, stop bool) {
	reason, msg, e, entries := m.unseenOnNode(sp.Path)
	if reason == "" {
		return st, false
	}
	if reason == ReasonNotSharedWithNode && m.mountedByAgent(sp.Path, e.Source) {
		m.takeOffUnseen(ctx, sp, stackedOn(entries, sp.Path, e.Source))
	}
	return failWith(st, reason, msg), true
}

// stackedOn counts the mounts of source on path: an agent without this
// check mounted once more on every pass.
func stackedOn(entries []MountEntry, path, source string) int {
	n := 0
	for _, e := range entries {
		if filepath.Clean(e.MountPoint) == filepath.Clean(path) && normalizeSource(e.Source) == normalizeSource(source) {
			n++
		}
	}
	return n
}

// mountedByAgent reports whether this agent recorded mounting source on path.
func (m *Manager) mountedByAgent(path, source string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.mounted[filepath.Clean(path)]
	return ok && normalizeSource(r.Export) == normalizeSource(source)
}

// takeOffUnseen unmounts, on the node, count mounts this agent made on the
// storage's mount point and cannot see. It leaves them when something on
// the node uses the path. The record goes once the node has no mount left
// there; until then the next pass tries again (unseenNodeMount).
func (m *Manager) takeOffUnseen(ctx context.Context, sp Spec, count int) {
	log := m.o.Logger.With("storage", sp.Name, "path", sp.Path)
	if m.o.InUse(sp.ID, sp.Path) {
		log.Warn("storagemount: a mount the agent cannot see is in use on the node, leaving it mounted")
		return
	}
	for done := 0; done < count; done++ {
		out, cmdErr, err := m.runUmount(ctx, storageKey(sp.ID), sp.Path)
		if err != nil {
			log.Warn("storagemount: umount of a mount the agent cannot see did not return", "err", err, "unmounted", done)
			return
		}
		if cmdErr != nil {
			log.Warn("storagemount: umount of a mount the agent cannot see failed", "err", cmdErr, "output", truncate(string(out), 400), "unmounted", done)
			return
		}
	}
	entries, err := readMountsAt(m.o.NodeMountinfoPath)
	if err != nil {
		return
	}
	if _, left := FindMount(entries, sp.Path); !left {
		m.forgetMount(sp.Path)
	}
	log.Warn("storagemount: unmounted mounts the agent could not see", "count", count)
}

// mountPointProblem is why the storage could not be mounted on spec.Path
// whatever the export does, by the refusals reconcileNFS makes before it
// mounts, without creating or taking off anything: another filesystem
// holds the path (heldByAnother); for an agent in a pod, the node has a
// mount there the agent does not see (unseenOnNode), or the path's nearest
// existing directory is not the same directory on the node
// (sharedWithNode), so the mount point the agent would create is not where
// the node mounts. "" when none applies.
func (m *Manager) mountPointProblem(ctx context.Context, spec Spec) (reason, msg string, err error) {
	entries, err := m.readMounts()
	if err != nil {
		// Not a refusal of the mount point: the probe cannot tell, and says
		// so as reconcile does (reason other). The cause is kept as text
		// rather than wrapped, so a missing mountinfo file is not taken for
		// a missing storage path by the caller's classification.
		return "", "", fmt.Errorf("cannot read mountinfo: %v", err)
	}
	if e, ok := FindMount(entries, spec.Path); ok {
		reason, msg := heldByAnother(e, spec)
		return reason, msg, nil
	}
	if m.o.NodeRoot == "" {
		return "", "", nil
	}
	if reason, msg, _, _ := m.unseenOnNode(spec.Path); reason != "" {
		return reason, msg, nil
	}
	// A probe has no storage id yet, so its calls are keyed by the path, as
	// probeDir's are.
	shared, err := m.sharedWithNode(ctx, "p:"+spec.Path, nearestExisting(spec.Path))
	if err != nil {
		return "", "", err
	}
	if !shared {
		return ReasonNotSharedWithNode, notSharedMessage(spec.Path), nil
	}
	return "", "", nil
}
