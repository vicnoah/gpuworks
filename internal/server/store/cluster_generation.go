package store

import (
	"context"

	"gorm.io/gorm"
)

// ClusterGeneration is the cluster generation the database records
// (docs/adr/0137-membership-and-cluster-generation.md): 0 for a cluster never
// restored, and 0 for a database whose schema predates the column (an image
// restored as it is, a cluster before its upgrade window). It never writes.
func (s *Store) ClusterGeneration(ctx context.Context) (uint64, error) {
	generation, _, err := clusterGeneration(s.db.WithContext(ctx))
	return generation, err
}

// clusterGeneration reads cluster_identities.generation, and whether the
// column exists.
func clusterGeneration(db *gorm.DB) (uint64, bool, error) {
	if !db.Migrator().HasColumn("cluster_identities", "generation") {
		return 0, false, nil
	}
	var rows []uint64
	if err := db.Raw("SELECT generation FROM cluster_identities WHERE id = 1").Scan(&rows).Error; err != nil {
		return 0, true, err
	}
	if len(rows) != 1 {
		return 0, true, ErrClusterNotInitialized
	}
	return rows[0], true, nil
}
