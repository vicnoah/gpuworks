//go:build linux && dqlite

package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"gpuworks.ai/gpuworks/internal/server/memberdata"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// materialManifestVersion 2 lists the trust-root files only (ADR 0148
// decision 2); version 1 listed every class.
const materialManifestVersion = 2
const maxMaterialManifestBytes = 16 << 20
const maxMaterialManifestFiles = 100000

// materialManifest is the portable mapping from content-addressed bytes to
// application consumer paths. A receiver must validate it against a current
// admitted source and must not install another member's private identity.
type materialManifest struct {
	Version        int                    `json:"version"`
	ClusterID      string                 `json:"cluster_id"`
	SourceMemberID uint64                 `json:"source_member_id"`
	SourceKey      string                 `json:"source_key"`
	Classes        []MaterialClass        `json:"classes"`
	Files          []materialManifestFile `json:"files"`
}

type materialManifestFile struct {
	Class  MaterialClass `json:"class"`
	Path   string        `json:"path"`
	SHA256 string        `json:"sha256"`
	Bytes  int64         `json:"bytes"`
}

func buildMaterialManifest(dataDir string, inventory MaterialInventory, local map[string]string, identity store.ClusterIdentity, memberID uint64, key string) ([]byte, error) {
	root, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	manifest := materialManifest{Version: materialManifestVersion, ClusterID: identity.ClusterID, SourceMemberID: memberID, SourceKey: key, Classes: slices.Clone(inventory.Classes)}
	for _, file := range inventory.Files {
		rel, err := filepath.Rel(root, file.Path)
		if err != nil {
			return nil, err
		}
		size := file.Bytes
		if !memberdata.Secret(file.Class) {
			// A class a member serves is listed only once its canonical
			// copy is durable; a secret has none (ADR 0148 decision 1).
			info, err := os.Lstat(local[file.SHA256])
			if err != nil || !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%s material has no durable canonical bytes", file.Class)
			}
			size = info.Size()
		}
		manifest.Files = append(manifest.Files, materialManifestFile{Class: file.Class, Path: filepath.ToSlash(rel), SHA256: file.SHA256, Bytes: size})
	}
	if err := validateMaterialManifest(manifest, identity, memberID, key); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(manifest)
	if err != nil || len(raw) > maxMaterialManifestBytes {
		return nil, errors.New("material manifest exceeds its limit")
	}
	return raw, nil
}

// copiedMaterialFiles answers the entries of m whose bytes members copy and
// serve, each digest once, in manifest order: every entry but the master key
// and the member identity, which stay on their member (ADR 0148 decision 1).
func copiedMaterialFiles(m materialManifest) []materialManifestFile {
	seen := make(map[string]bool, len(m.Files))
	out := make([]materialManifestFile, 0, len(m.Files))
	for _, file := range m.Files {
		if memberdata.Secret(file.Class) || seen[file.SHA256] {
			continue
		}
		seen[file.SHA256] = true
		out = append(out, file)
	}
	return out
}

// errMaterialManifestVersion is a manifest of another version. A member
// that reads one has no answer about it, not a negative one: members of the
// two versions do not run together, and a publication of the earlier version
// stays until its source publishes again (ADR 0148 decision 2).
var errMaterialManifestVersion = errors.New("material manifest is of another version")

// errMaterialManifestEarlierVersion is a manifest of an earlier version than
// this member's: a source that has not come back since the stop-all upgrade.
// It is errMaterialManifestVersion too. A readiness proof leaves such a
// source out instead of waiting for it (ADR 0148 decision 2).
var errMaterialManifestEarlierVersion = fmt.Errorf("%w: an earlier one", errMaterialManifestVersion)

// earlierMaterialManifest reads a publication of an earlier manifest
// version, strictly below this member's, for its files only, after checking
// its source: a member keeps the copies of the trust roots it lists, and
// serves them, until its source publishes again (ADR 0148 decision 2). Its
// data-class entries are no longer listed by anyone; manifestDigestsOf drops
// them. A later version is no publication this member can read.
//
// compat: until v26.12 members stopped for the upgrade that published manifest version 1 and have not come back
func earlierMaterialManifest(raw []byte, clusterID string, memberID uint64, key string) (materialManifest, error) {
	var manifest materialManifest
	if len(raw) == 0 || len(raw) > maxMaterialManifestBytes {
		return manifest, errors.New("material manifest exceeds its limit")
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return materialManifest{}, err
	}
	if manifest.Version <= 0 || manifest.Version >= materialManifestVersion {
		return materialManifest{}, errors.New("material manifest is not of an earlier version")
	}
	if manifest.ClusterID == "" || manifest.ClusterID != clusterID || manifest.SourceMemberID == 0 || manifest.SourceMemberID != memberID || manifest.SourceKey != key {
		return materialManifest{}, errors.New("material manifest source identity differs")
	}
	return manifest, nil
}

func validateMaterialManifest(m materialManifest, identity store.ClusterIdentity, memberID uint64, key string) error {
	if m.Version > 0 && m.Version < materialManifestVersion {
		return errMaterialManifestEarlierVersion
	}
	if m.Version != materialManifestVersion {
		return errMaterialManifestVersion
	}
	if m.ClusterID == "" || m.ClusterID != identity.ClusterID || m.SourceMemberID == 0 || m.SourceMemberID != memberID || !validMaterialDigest(m.SourceKey) || m.SourceKey != key {
		return errors.New("material manifest source identity differs")
	}
	if len(m.Classes) != len(requiredMaterialClasses) || !slices.Equal(m.Classes, requiredMaterialClasses) || len(m.Files) == 0 || len(m.Files) > maxMaterialManifestFiles {
		return errors.New("material manifest has incomplete coverage")
	}
	lastClass, lastPath := MaterialClass(""), ""
	seenPaths := make(map[string]materialManifestFile, len(m.Files))
	seenDigests := make(map[string]int64, len(m.Files))
	for _, file := range m.Files {
		if !validMaterialDigest(file.SHA256) || file.Bytes <= 0 || file.Bytes > maxMaterialReplicaBytes || !validMaterialConsumerPath(file.Class, file.Path) {
			return fmt.Errorf("material manifest has invalid %s path or bytes", file.Class)
		}
		if tier, _ := memberdata.TierOf(file.Class); tier != memberdata.TierTrustRoot {
			return fmt.Errorf("material manifest lists %s, which is not a trust root", file.Class)
		}
		if file.Class < lastClass || (file.Class == lastClass && file.Path <= lastPath) {
			return errors.New("material manifest files are not sorted and unique")
		}
		if _, exists := seenPaths[file.Path]; exists {
			return errors.New("material manifest assigns contradictory bytes or classes to a path")
		}
		if size, exists := seenDigests[file.SHA256]; exists && size != file.Bytes {
			return errors.New("material manifest assigns different sizes to one digest")
		}
		seenPaths[file.Path] = file
		seenDigests[file.SHA256] = file.Bytes
		lastClass, lastPath = file.Class, file.Path
	}
	return nil
}

func parseMaterialManifest(raw []byte, identity store.ClusterIdentity, memberID uint64, key string) (materialManifest, error) {
	var manifest materialManifest
	if len(raw) == 0 || len(raw) > maxMaterialManifestBytes {
		return manifest, errors.New("material manifest exceeds its limit")
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return materialManifest{}, err
	}
	if err := validateMaterialManifest(manifest, identity, memberID, key); err != nil {
		return materialManifest{}, err
	}
	canonical, err := json.Marshal(manifest)
	if err != nil || !bytes.Equal(canonical, raw) {
		return materialManifest{}, errors.New("material manifest is not canonical")
	}
	return manifest, nil
}
