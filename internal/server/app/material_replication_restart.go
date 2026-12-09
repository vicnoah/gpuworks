//go:build linux && dqlite

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// errMaterialSourceUnpublished is the restart check's answer for a source that
// has published no manifest yet, as a member that has just joined. There is
// nothing to compare, so the cycle replicates in full; it is not a finding
// about material and must not close a proof made since.
var errMaterialSourceUnpublished = errors.New("material source has published no manifest")

// judgeOwnMaterialAgainstPublication compares this member's current
// inventory with the manifest it publishes (raw is that manifest's bytes,
// replicaRoot its canonical copies). A published path it lost, bytes the
// publication does not list, or any other difference is a verdict (ADR 0095
// decisions 1 and 3); unpublished reports a difference made only of entries
// added or removed in a class that binds through publication, which is
// pending work for the next publication (decision 2).
func judgeOwnMaterialAgainstPublication(dataDir string, inventory MaterialInventory, manifest materialManifest, raw []byte, replicaRoot string, expected store.ClusterIdentity, memberID uint64, sourceKey string) (unpublished bool, err error) {
	if err := checkMaterialPendingUnpublished(inventory.Pending, manifest); err != nil {
		return false, err
	}
	unpublished, err = materialInventoryOnlyUnpublished(dataDir, inventory, manifest)
	if err != nil || unpublished {
		return unpublished, err
	}
	// Bytes the publication does not name have no canonical copy yet, as
	// after an offline edit of this member's own files; that is the
	// difference from the publication, not a lost copy.
	listed := make(map[string]bool, len(manifest.Files))
	for _, file := range manifest.Files {
		listed[file.SHA256] = true
	}
	paths := make(map[string]string, len(inventory.Files))
	for _, file := range inventory.Files {
		if !listed[file.SHA256] {
			return false, fmt.Errorf("%w: unpublished %s material", errMaterialRestartUnpublishedBytes, file.Class)
		}
		paths[file.SHA256] = filepath.Join(replicaRoot, file.SHA256[:2], file.SHA256)
	}
	current, err := buildMaterialManifest(dataDir, inventory, paths, expected, memberID, sourceKey)
	if err != nil {
		return false, err
	}
	if !bytes.Equal(current, raw) {
		return false, errors.New("material restart inventory differs from published bytes")
	}
	return false, nil
}

// errMaterialInventoryUnpublished is the self-check's answer when the only
// difference from this member's publication is references added or removed
// in a class whose bytes bind through publication (ADR 0095), as when the
// leader has just registered a model with a logo. Every published byte was
// still checked; the full pass that follows republishes. It is pending work,
// not a finding about material.
var errMaterialInventoryUnpublished = errors.New("material inventory changed since its publication")

// errMaterialRestartUnpublishedBytes is the restart check's verdict when this
// member holds bytes its own publication does not list, as after an offline
// edit of its own files (GWKS-766). It closes the member like any difference
// from the publication; the full pass that follows republishes.
var errMaterialRestartUnpublishedBytes = errors.New("material restart inventory differs from published bytes")

// unpublishedMaterialClasses are the classes whose newly referenced bytes may
// reach a member after the database reference does (ADR 0095 decisions 1, 2 and 13).
var unpublishedMaterialClasses = map[MaterialClass]bool{MaterialModelLogo: true, MaterialBenchmarkDetail: true}

// checkMaterialReplicationRestart restores scheduling observations only. It
// never publishes material, installs consumers, or grants business readiness.
// Public authorization/phase revisions and the full pointer detect intervening
// public transitions. Like a normal replication cycle, this does not promise
// detection of native configuration ABA or restoration by arbitrary raw SQL.
func checkMaterialReplicationRestart(ctx context.Context, dataDir string, st *store.Store, bundle *enrollmentBundle, sourceID uint64, sourceKey string, expected store.ClusterIdentity, members []store.ClusterTransportMember) (store.MaterialManifestRecord, error) {
	return checkMaterialReplicationRestartWithGrant(ctx, dataDir, st, bundle, sourceID, sourceKey, expected, members, func(ctx context.Context) (uint64, []store.ClusterTransportMember, error) {
		return st.GrantClusterMembership(ctx, expected, sourceKey)
	})
}

func checkMaterialReplicationRestartWithGrant(ctx context.Context, dataDir string, st *store.Store, bundle *enrollmentBundle, sourceID uint64, sourceKey string, expected store.ClusterIdentity, members []store.ClusterTransportMember, grant func(context.Context) (uint64, []store.ClusterTransportMember, error)) (result store.MaterialManifestRecord, err error) {
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if st == nil || sourceID == 0 || len(members) < 2 || grant == nil || !slices.ContainsFunc(members, func(m store.ClusterTransportMember) bool {
		return m.ID == sourceID && m.KeyFingerprint == sourceKey && bundle != nil && m.EnrollmentOrigin == bundle.info.PublicURL
	}) {
		return result, errors.New("material restart requires the current source and peers")
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return result, err
	}
	defer func() {
		rootErr, closeErr, canceled := checkMaterialDataRoot(dataDir, root), root.Close(), ctx.Err()
		if rootErr != nil || closeErr != nil || canceled != nil {
			err = errors.Join(err, rootErr, closeErr, canceled)
		}
		if err != nil {
			result = store.MaterialManifestRecord{}
		}
	}()
	if err := checkMaterialDataRoot(dataDir, root); err != nil {
		return result, err
	}
	revision, current, err := grant(ctx)
	if err != nil {
		return result, err
	}
	if revision == 0 || !slices.Equal(current, members) {
		return result, errors.New("material restart membership differs from observation")
	}
	phase, err := st.ReadMaintenancePhase(ctx)
	if err != nil {
		return result, err
	}
	if phase.Phase != store.MaintenanceServing {
		return result, store.ErrMaintenanceNotServing
	}
	pointer, err := st.MaterialManifestBySource(ctx, int64(sourceID))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return result, errMaterialSourceUnpublished
	}
	if err != nil {
		return result, err
	}
	if pointer.ClusterID != expected.ClusterID || pointer.SourceKey != sourceKey || !validMaterialDigest(pointer.Digest) || pointer.Bytes <= 0 || pointer.Bytes > maxMaterialManifestBytes || pointer.RecordedAt.IsZero() {
		return result, errors.New("material restart pointer differs from current source")
	}
	canonical, err := filepath.Abs(dataDir)
	if err != nil {
		return result, err
	}
	receiver, err := newMaterialReceiver(filepath.Join(canonical, "material-replicas"), sourceID)
	if err != nil {
		return result, err
	}
	if err := checkLocalRestartMaterial(ctx, dataDir, st, receiver, expected, pointer); err != nil {
		return result, err
	}
	// No SQL snapshot/transaction is kept open while a peer verifies its own
	// current bytes, index and installed consumer paths over pinned mutual TLS.
	// Every member is asked before anything is decided: a partitioned or
	// pending member is no evidence about these bytes and the repair run that
	// follows handles it, but it must not hide a later member's verdict.
	if err := confirmMaterialMembers(ctx, st, pointer, sourceID, members, materialActionInstalled, func(member store.ClusterTransportMember) error {
		client, err := memberMaterialClient(bundle, member.EnrollmentOrigin, member.KeyFingerprint)
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()
		return checkRemoteInstalledMaterialManifest(ctx, client, member.EnrollmentOrigin, pointer.Digest, sourceID, member.ID)
	}); err != nil {
		return result, err
	}
	// Repeat every local validation after HTTP; a successful earlier parse or
	// hash is not evidence that mutable source/consumer files stayed unchanged.
	if err := checkLocalRestartMaterial(ctx, dataDir, st, receiver, expected, pointer); err != nil {
		return result, err
	}
	finalRevision, finalMembers, err := grant(ctx)
	if err != nil {
		return result, err
	}
	finalPhase, err := st.ReadMaintenancePhase(ctx)
	if err != nil {
		return result, err
	}
	latest, err := st.MaterialManifestBySource(ctx, int64(sourceID))
	if err != nil {
		return result, err
	}
	if finalRevision != revision || !slices.Equal(finalMembers, members) || finalPhase != phase || !sameBootstrapMaterialPointers([]store.MaterialManifestRecord{pointer}, []store.MaterialManifestRecord{latest}) {
		return result, errors.New("material restart authorization, phase or pointer changed")
	}
	return pointer, nil
}

func checkLocalRestartMaterial(ctx context.Context, dataDir string, st *store.Store, receiver *materialReceiver, expected store.ClusterIdentity, pointer store.MaterialManifestRecord) error {
	manifestPath := filepath.Join(receiver.root, pointer.Digest[:2], pointer.Digest)
	if err := checkReceivedMaterialRow(ctx, st, receiver, pointer.Digest, manifestPath); err != nil {
		return err
	}
	raw, err := readReceivedMaterial(ctx, manifestPath, pointer.Digest, pointer.Bytes)
	if err != nil {
		return err
	}
	manifest, err := parseMaterialManifest(raw, expected, receiver.memberID, pointer.SourceKey)
	if err != nil {
		return err
	}
	inventory, err := InspectRequiredMaterials(ctx, dataDir, st)
	if err != nil {
		return err
	}
	unpublished, err := judgeOwnMaterialAgainstPublication(dataDir, inventory, manifest, raw, receiver.root, expected, receiver.memberID, pointer.SourceKey)
	if err != nil {
		return err
	}
	digests := []string{pointer.Digest}
	verified := map[string]bool{pointer.Digest: true}
	for _, file := range manifest.Files {
		if !verified[file.SHA256] {
			verified[file.SHA256] = true
			digests = append(digests, file.SHA256)
		}
	}
	if err := checkReceivedMaterialRows(ctx, st, receiver, digests); err != nil {
		return err
	}
	clear(verified)
	for _, file := range manifest.Files {
		if verified[file.SHA256] {
			continue
		}
		if err := verifyReceivedMaterial(ctx, filepath.Join(receiver.root, file.SHA256[:2], file.SHA256), file.SHA256, file.Bytes); err != nil {
			return err
		}
		verified[file.SHA256] = true
	}
	if err := checkMaterialConsumerReferences(ctx, st, receiver, manifest); err != nil {
		return err
	}
	if err := checkInstalledMaterialManifest(ctx, receiver, manifest); err != nil {
		return err
	}
	if err := checkReceivedMaterialRows(ctx, st, receiver, digests); err != nil {
		return err
	}
	if unpublished {
		return errMaterialInventoryUnpublished
	}
	return nil
}

// checkMaterialPendingUnpublished rejects a pending reference this member's
// own published manifest already lists. Such a path is published material
// that this member lost, which stays a verdict (ADR 0095 decision 1).
func checkMaterialPendingUnpublished(pending []string, published materialManifest) error {
	if len(pending) == 0 {
		return nil
	}
	listed := make(map[string]MaterialClass, len(published.Files))
	for _, file := range published.Files {
		listed[file.Path] = file.Class
	}
	for _, path := range pending {
		if class, ok := listed[path]; ok {
			return fmt.Errorf("published %s material %s is missing locally", class, path)
		}
	}
	return nil
}

// checkOwnPublishedMaterialPending applies checkMaterialPendingUnpublished to
// the manifest this source currently publishes. It reads that manifest only
// when something is pending; without a publication nothing can be lost.
func checkOwnPublishedMaterialPending(ctx context.Context, dataDir string, st *store.Store, sourceID uint64, sourceKey string, expected store.ClusterIdentity, pending []string) error {
	if len(pending) == 0 {
		return nil
	}
	pointer, err := st.MaterialManifestBySource(ctx, int64(sourceID))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if pointer.ClusterID != expected.ClusterID || pointer.SourceKey != sourceKey || !validMaterialDigest(pointer.Digest) || pointer.Bytes <= 0 || pointer.Bytes > maxMaterialManifestBytes {
		return errors.New("published material manifest differs from current sender")
	}
	root, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return err
	}
	raw, err := readReceivedMaterial(ctx, filepath.Join(root, "material-replicas", pointer.Digest[:2], pointer.Digest), pointer.Digest, pointer.Bytes)
	if err != nil {
		return fmt.Errorf("read own published material manifest: %w", err)
	}
	manifest, err := parseMaterialManifest(raw, expected, sourceID, sourceKey)
	if err != nil {
		return err
	}
	return checkMaterialPendingUnpublished(pending, manifest)
}

// checkOwnPublishedMaterial judges a full pass's scan against the manifest
// this member publishes, as the periodic check does (ADR 0095 decisions 1 to
// 3). The cycle runs it on the passes the periodic check skips (a forced
// installation, a changed membership), so that a difference in this member's
// own material is a verdict there too instead of being republished
// unnoticed. Without a publication of this member there is nothing to
// compare. A difference only of entries in a class that binds through
// publication is pending work, not a verdict.
func checkOwnPublishedMaterial(ctx context.Context, dataDir string, st *store.Store, sourceID uint64, sourceKey string, expected store.ClusterIdentity, inventory MaterialInventory) error {
	pointer, err := st.MaterialManifestBySource(ctx, int64(sourceID))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if pointer.ClusterID != expected.ClusterID || pointer.SourceKey != sourceKey || !validMaterialDigest(pointer.Digest) || pointer.Bytes <= 0 || pointer.Bytes > maxMaterialManifestBytes {
		return errors.New("published material manifest differs from current sender")
	}
	root, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	replicas := filepath.Join(root, "material-replicas")
	raw, err := readReceivedMaterial(ctx, filepath.Join(replicas, pointer.Digest[:2], pointer.Digest), pointer.Digest, pointer.Bytes)
	if err != nil {
		return fmt.Errorf("read own published material manifest: %w", err)
	}
	manifest, err := parseMaterialManifest(raw, expected, sourceID, sourceKey)
	if err != nil {
		return err
	}
	_, err = judgeOwnMaterialAgainstPublication(dataDir, inventory, manifest, raw, replicas, expected, sourceID, sourceKey)
	return err
}

// materialInventoryOnlyUnpublished reports whether the current inventory
// differs from the published manifest, and only by whole entries of the
// classes in unpublishedMaterialClasses added or removed. Any other
// difference, or the same path with other bytes, answers false and leaves the
// verdict to the exact comparison.
func materialInventoryOnlyUnpublished(dataDir string, inventory MaterialInventory, manifest materialManifest) (bool, error) {
	root, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return false, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return false, err
	}
	type entry struct {
		class MaterialClass
		path  string
	}
	published := make(map[entry]string, len(manifest.Files))
	for _, file := range manifest.Files {
		published[entry{file.Class, file.Path}] = file.SHA256
	}
	differs := false
	for _, file := range inventory.Files {
		rel, err := filepath.Rel(root, file.Path)
		if err != nil {
			return false, err
		}
		key := entry{file.Class, filepath.ToSlash(rel)}
		digest, ok := published[key]
		delete(published, key)
		if ok && digest == file.SHA256 {
			continue
		}
		if ok || !unpublishedMaterialClasses[file.Class] {
			return false, nil
		}
		differs = true
	}
	for key := range published {
		if !unpublishedMaterialClasses[key.class] {
			return false, nil
		}
		differs = true
	}
	return differs, nil
}
