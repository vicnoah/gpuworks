//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"time"

	"gpuworks.ai/gpuworks/internal/server/materialsync"
)

// The same cleanup goes through this member's canonical copies
// (material-replicas/, ADR 0148 decisions 1 and 4). The copies it keeps are
// exactly: (a) the keys of the wanted set; (b) the published manifests of
// members that are not revoked; (c) their non-secret trust-root entries; (d)
// a manifest received by push in transit and its non-secret trust-root
// entries. A copy whose key a derivation of this process wanted, or that
// this process wrote or took for a majority write, is a data candidate,
// with the consumer files' grace and limit. Any other copy is removed at the
// next cleanup, after this member's index row of it: a copy of another
// member's master key or identity left by an earlier version, an
// interrupted push's, and this member's own trust roots no publication
// lists yet, which its pass writes again. The holder routes open only after
// the first cleanup.

// materialCopiesDirectory is the canonical copies' directory under the data
// directory.
const materialCopiesDirectory = "material-replicas"

// materialCopySweep is what the cleanup of the canonical copies needs
// besides the wanted set: the holder routes' state, the cluster and this
// member.
type materialCopySweep struct {
	holders   *materialHolders
	clusterID string
	self      uint64
}

// copiesKept answers which canonical copies the cleanup keeps whatever the
// wanted set says: (b), (c) and (d). The publications are read once, here:
// they end the transits they supersede and replace the recent manifests,
// so a superseded manifest is served until here and kept no longer (ADR
// 0148 decision 1); the transits are read at each call, so a push taken
// since is kept too.
func (h *materialHolders) copiesKept(ctx context.Context, st materialReaderSource, clusterID, replicas string) (func(digest string, now time.Time) bool, error) {
	pointers, err := st.AdmittedMaterialManifests(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	h.observePointers(pointers)
	h.cleanedUp(pointers, time.Now())
	published := h.listedBy(clusterID, replicas, pointers)
	return func(digest string, now time.Time) bool {
		if published.served[digest] {
			return true
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.inTransitLocked(digest, now)
	}, nil
}

// heldSince answers whether a push held digest for a majority write after
// since.
func (h *materialHolders) heldSince(digest string, since time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	hold, ok := h.held[digest]
	return ok && hold.at.After(since)
}

// keptCopy answers whether this process wrote or took digest for a
// majority write and its cleanup has not removed it since.
func (h *materialHolders) keptCopy(digest string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.kept[digest]
}

// keepKeptCopies forgets the kept digests that still does not name: copies
// that are gone or were removed.
func (h *materialHolders) keepKeptCopies(still map[string]bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for digest := range h.kept {
		if !still[digest] {
			delete(h.kept, digest)
		}
	}
}

// materialCopyCandidates lists the canonical copies under data that keep
// does not keep, by path relative to data: a data candidate when known says
// so, otherwise one removed at once. Stages and names that are not a digest
// under its own prefix are not candidates.
func materialCopyCandidates(data *os.Root, keep, known func(digest string) bool) ([]materialsync.Candidate, error) {
	prefixes, err := fsReadDir(data, materialCopiesDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var candidates []materialsync.Candidate
	for _, prefix := range prefixes {
		if !prefix.IsDir() {
			continue
		}
		dir := path.Join(materialCopiesDirectory, prefix.Name())
		entries, err := fsReadDir(data, dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			digest := entry.Name()
			if !entry.Type().IsRegular() || !validMaterialDigest(digest) || digest[:2] != prefix.Name() || keep(digest) {
				continue
			}
			info, err := entry.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			candidates = append(candidates, materialsync.Candidate{Path: path.Join(dir, digest), ModTime: info.ModTime(), Data: known(digest)})
		}
	}
	return candidates, nil
}

// materialCopyDigest answers the digest of a canonical copy's candidate
// path, false for a consumer file.
func materialCopyDigest(name string) (string, bool) {
	dir, digest := path.Split(name)
	if path.Dir(path.Clean(dir)) != materialCopiesDirectory || !validMaterialDigest(digest) {
		return "", false
	}
	return digest, true
}

// keep answers the canonical copies the cleanup keeps this time, from the
// wanted set and the holder routes' state.
func (s *materialCopySweep) keep(ctx context.Context, st materialReaderSource, dataDir string, wanted materialWanted) (func(digest string, now time.Time) bool, error) {
	kept, err := s.holders.copiesKept(ctx, st, s.clusterID, filepath.Join(dataDir, materialCopiesDirectory))
	if err != nil {
		return nil, err
	}
	keys := make(map[string]bool, len(wanted.Items))
	for _, item := range wanted.Items {
		keys[item.Key] = true
	}
	return func(digest string, now time.Time) bool {
		return keys[digest] || kept(digest, now)
	}, nil
}
