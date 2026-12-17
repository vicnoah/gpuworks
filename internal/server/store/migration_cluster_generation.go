package store

import "gorm.io/gorm"

// addClusterGeneration adds cluster_identities.generation, the cluster
// generation a restore writes (ClusterIdentity.Generation). A cluster that
// was never restored is generation 0, which is what every existing row gets
// (docs/adr/0137-membership-and-cluster-generation.md).
func addClusterGeneration(db *gorm.DB) error {
	if !db.Migrator().HasTable("cluster_identities") || db.Migrator().HasColumn("cluster_identities", "generation") {
		return nil
	}
	return db.Exec(`ALTER TABLE cluster_identities ADD COLUMN generation integer NOT NULL DEFAULT 0 CONSTRAINT cluster_generation CHECK (generation >= 0)`).Error
}
