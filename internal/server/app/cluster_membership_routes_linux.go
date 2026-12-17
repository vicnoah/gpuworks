//go:build linux && dqlite

package app

import (
	"context"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/clustermembers"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// clusterMembershipRoutes serves the member list, removal and replacement on
// the enrollment listener (docs/adr/0137 decision 6), through this member's
// database node and its one membership change. A store without a database
// node of its own serves none of them.
func clusterMembershipRoutes(st *store.Store, bundle *enrollmentBundle) api.ClusterMembership {
	node, ok := st.ClusterMembershipNode()
	if !ok || bundle == nil {
		return nil
	}
	clusterID := bundle.info.ClusterID
	admissions := func(ctx context.Context) ([]clustermembers.Admission, error) {
		rows, err := st.ClusterTransportAdmissions(ctx, clusterID)
		if err != nil {
			return nil, err
		}
		out := make([]clustermembers.Admission, 0, len(rows))
		for _, row := range rows {
			out = append(out, clustermembers.Admission{KeyFingerprint: row.KeyFingerprint, Address: row.Address, RevokedAt: row.RevokedAt})
		}
		return out, nil
	}
	return clustermembers.New(clusterID, node, admissions, newMembershipChangeOn(node, st, clusterID), revocationDelivery(st, bundle))
}
