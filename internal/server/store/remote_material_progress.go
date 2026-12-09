package store

import (
	"context"
	"database/sql"
	"net"

	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// ReadRemoteMaterialProgress counts, through the same existing read-only remote
// database and member checks as ReadRemoteClusterMaterials, how far material
// replication has come across the cluster: the bound members that have
// published a material manifest, and all remote material receipts recorded.
//
// Unlike that reader it answers while manifests are missing and whatever role
// the members have, as during an installation's start: the requester must be
// one of the bound members and the cluster must be serving. The counts are a
// read of existing rows; they grant nothing.
func ReadRemoteMaterialProgress(ctx context.Context, expected ClusterIdentity, provider cluster.Member, providerKey, requesterKey, databaseName string, dial func(context.Context, string) (net.Conn, error)) (sources int, receipts int64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if !validClusterDigest(expected.ClusterID, 16) || !validClusterDigest(expected.CAFingerprint, 32) || expected.Protocol != ClusterProtocolVersion {
		return 0, 0, ErrClusterIdentityConflict
	}
	if !validClusterDigest(providerKey, 32) || !validClusterDigest(requesterKey, 32) {
		return 0, 0, ErrClusterAdmissionRejected
	}
	_, err = cluster.ReadRemoteExistingReadSnapshot(ctx, provider, databaseName, dial, func(ctx context.Context, tx *sql.Tx, first cluster.QuorumProof) error {
		var err error
		sources, receipts, err = readClosedClusterMaterialProgress(ctx, tx, expected, provider, providerKey, requesterKey, first.Members)
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	return sources, receipts, nil
}

func readClosedClusterMaterialProgress(ctx context.Context, tx *sql.Tx, expected ClusterIdentity, provider cluster.Member, providerKey, requesterKey string, native []cluster.Member) (int, int64, error) {
	_, members, err := readClosedClusterDiscovery(ctx, tx, expected, provider, providerKey, requesterKey, native)
	if err != nil {
		return 0, 0, err
	}
	requesterBound := false
	keys := make(map[int64]string, len(members))
	ids := make([]int64, 0, len(members))
	for _, member := range members {
		requesterBound = requesterBound || member.KeyFingerprint == requesterKey
		keys[int64(member.ID)] = member.KeyFingerprint
		ids = append(ids, int64(member.ID))
	}
	if !requesterBound {
		return 0, 0, ErrClusterAdmissionRejected
	}
	db, err := bindClosedFactsTx(ctx, tx)
	if err != nil {
		return 0, 0, err
	}
	phase, err := (&Store{db: db, storeState: &storeState{}}).ReadMaintenancePhase(ctx)
	if err != nil {
		return 0, 0, err
	}
	if err := requireServingClusterPhase(phase); err != nil {
		return 0, 0, err
	}
	var pointers []MaterialManifestRecord
	if err := db.Where("source_member_id IN ?", ids).Find(&pointers).Error; err != nil {
		return 0, 0, err
	}
	// A pointer counts for the member it names only while it carries that
	// member's key in this cluster: one left by an earlier holder of the ID
	// is not this member's publication.
	published := make(map[int64]bool, len(pointers))
	for _, pointer := range pointers {
		if pointer.ClusterID == expected.ClusterID && pointer.SourceKey == keys[pointer.SourceMemberID] {
			published[pointer.SourceMemberID] = true
		}
	}
	var receipts int64
	if err := db.Model(&MaterialRemoteReceipt{}).Count(&receipts).Error; err != nil {
		return 0, 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	return len(published), receipts, nil
}
