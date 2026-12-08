package store

import (
	"context"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// CheckBusinessReads exercises the settings, node and login tables.
// It returns no business data and does not seed, recover, or authorize writes.
// Ordinary replicated reads may reach the leader; the HTTP entry must retain
// its separate current membership and material admission checks.
func (s *Store) CheckBusinessReads(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	// Store holds mutexes, so this read uses its own value instead of copying s.
	// A replicated store reads on connections of its own, never behind the
	// business pool's statements (ADR 0109 decision 14).
	scoped := &Store{db: s.readinessHandle().WithContext(ctx)}
	if err := scoped.RequireServingMaintenancePhase(ctx); err != nil {
		return err
	}
	// Bounded real column reads detect broken business tables without loading
	// a fleet or publishing node details, login identities, or password hashes.
	// The settings read proves the table answers and nothing about its values:
	// one setting that does not parse is that setting's fault, reported by
	// GET /settings and by its readers, and must not take every member out of
	// the entry while the rest of the service works.
	var settingRows []Setting
	if err := scoped.db.Select("key", "value").Limit(1).Find(&settingRows).Error; err != nil {
		return err
	}
	var nodeIDs []uint
	if err := scoped.db.Model(&Node{}).Limit(1).Pluck("id", &nodeIDs).Error; err != nil {
		return err
	}
	var users []User
	t := scoped.defaultTenant()
	if err := t.users(t.db()).Limit(1).Find(&users).Error; err != nil {
		return err
	}
	return ctx.Err()
}

// readinessHandle is the handle CheckBusinessReads reads through.
func (s *Store) readinessHandle() *gorm.DB {
	if s.readinessDB != nil {
		return s.readinessDB
	}
	return s.db
}

// DatabaseNodeLeader is what this member's own database node says about its
// leader (ADR 0109 decision 14); a store without a node of its own always
// knows one. It does no I/O.
func (s *Store) DatabaseNodeLeader() cluster.NodeLeader {
	if s == nil || s.nodeLeader == nil {
		return cluster.NodeLeader{Known: true}
	}
	return s.nodeLeader()
}
