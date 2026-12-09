package store

import (
	"testing"

	"gorm.io/gorm"
)

// Run with the tag the store's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestBenchmarkTenants' ./internal/server/store/

// benchmarkRebuild is migration 272: benchmark_runs rebuilt with tenant_id.
func benchmarkRebuild() ownedRebuild {
	return ownedRebuild{
		name:    "benchmark_tenants",
		version: 272,
		tables:  []string{"benchmark_runs"},
		// Runs 3 and 4 with a point each, and run 5 given out and deleted
		// so the sequence is ahead of the rows; run 4 has no creator.
		seed: func(t *testing.T, db *gorm.DB) {
			if !db.Migrator().HasTable("benchmark_runs") {
				return
			}
			execAll(t, db,
				`INSERT INTO benchmark_runs (id, name, target_kind, load_origin, state, created_by, created_at) VALUES (3, 'grid', 'external', 'server', 'done', 7, '2026-11-01 00:00:00'), (4, 'slo', 'instance', 'node-a', 'running', 0, '2026-11-02 00:00:00'), (5, 'gone', 'external', 'server', 'failed', 7, '2026-11-03 00:00:00')`,
				`DELETE FROM benchmark_runs WHERE id = 5`,
				`INSERT INTO benchmark_points (run_id, seq, concurrency, state) VALUES (3, 1, 4, 'done'), (4, 1, 8, 'running')`)
		},
		rows: []string{
			`SELECT 'r|' || id || '|' || name || '|' || target_kind || '|' || load_origin || '|' || state || '|' || created_by || '|' || created_at FROM benchmark_runs ORDER BY id`,
			`SELECT 'p|' || run_id || '|' || seq || '|' || concurrency || '|' || state FROM benchmark_points ORDER BY run_id, seq`,
		},
		sequences: map[string]int64{"benchmark_runs": 5},
		indexes: map[string]string{
			"idx_benchmark_runs_tenant":         "(`tenant_id`)",
			"idx_benchmark_runs_tenant_state":   "(`tenant_id`,`state`)",
			"idx_benchmark_runs_tenant_creator": "(`tenant_id`,`created_by`)",
			"idx_benchmark_runs_state":          "(`state`)",
			"idx_benchmark_runs_created_by":     "(`created_by`)",
			"idx_benchmark_runs_load_origin":    "(`load_origin`)",
		},
		rewritten: []int{41, 42, 53, 58, 215, 263},
		plans: []ownedPlan{
			{`SELECT * FROM benchmark_runs WHERE tenant_id = ? ORDER BY id desc`, "idx_benchmark_runs_tenant", []any{DefaultTenantID}},
			{`SELECT count(*) FROM benchmark_runs WHERE tenant_id = ? AND state IN (?, ?)`, "idx_benchmark_runs_tenant_state", []any{DefaultTenantID, "pending", "running"}},
			{`SELECT count(*) FROM benchmark_runs WHERE tenant_id = ? AND state = ?`, "idx_benchmark_runs_tenant_state", []any{DefaultTenantID, "queued"}},
			{`SELECT count(*) FROM benchmark_runs WHERE tenant_id = ? AND created_by = ?`, "idx_benchmark_runs_tenant_creator", []any{DefaultTenantID, 7}},
		},
		apply: addBenchmarkTenants,
	}
}

// Migration 272 puts every benchmark run in the default tenant, copies every
// run and leaves the points alone, keeps the AUTOINCREMENT record and builds
// the table the entity describes, from every schema a database may come
// from.
func TestBenchmarkTenantsMigration(t *testing.T) {
	testRebuild(t, benchmarkRebuild())
}
