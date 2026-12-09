package store

import (
	"testing"

	"gorm.io/gorm"
)

// Run with the tag the store's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestBatchTenants' ./internal/server/store/

// batchRebuild is migration 271: batches and batch_files rebuilt with
// tenant_id.
func batchRebuild() ownedRebuild {
	return ownedRebuild{
		name:    "batch_tenants",
		version: 271,
		tables:  []string{"batch_files", "batches"},
		seed: func(t *testing.T, db *gorm.DB) {
			if !db.Migrator().HasTable("batches") {
				return
			}
			execAll(t, db,
				`INSERT INTO batch_files (id, user_id, api_key_id, purpose, filename, bytes, lines, created_at) VALUES ('file-in', 1, 3, 'batch', 'in.jsonl', 10, 2, '2026-11-01 00:00:00'), ('file-out', 1, 3, 'batch_output', 'out.jsonl', 20, 0, '2026-11-02 00:00:00')`,
				`INSERT INTO batches (id, user_id, api_key_id, endpoint, input_file_id, completion_window, status, created_at, expires_at) VALUES ('batch_a', 1, 3, '/v1/chat/completions', 'file-in', '24h', 'completed', '2026-11-01 00:00:00', '2026-11-02 00:00:00'), ('batch_b', 0, 5, '/v1/chat/completions', 'file-in', '24h', 'validating', '2026-11-03 00:00:00', '2026-11-04 00:00:00')`,
				`INSERT INTO batch_metadata (batch_id, key, value) VALUES ('batch_a', 'team', 'search')`)
		},
		rows: []string{
			`SELECT 'f|' || id || '|' || user_id || '|' || api_key_id || '|' || purpose || '|' || created_at FROM batch_files ORDER BY id`,
			`SELECT 'b|' || id || '|' || user_id || '|' || api_key_id || '|' || status || '|' || input_file_id FROM batches ORDER BY id`,
			`SELECT 'm|' || batch_id || '|' || key || '|' || value FROM batch_metadata ORDER BY batch_id, key`,
		},
		indexes: map[string]string{
			"idx_batches_tenant_created":     "(`tenant_id`,`created_at`,`id`)",
			"idx_batches_tenant_user":        "(`tenant_id`,`user_id`)",
			"idx_batch_files_tenant_created": "(`tenant_id`,`created_at`,`id`)",
			"idx_batches_user_created":       "(`user_id`,`created_at`,`id`)",
			"idx_batches_input_file_id":      "(`input_file_id`)",
		},
		rewritten: []int{187, 215},
		plans: []ownedPlan{
			{`SELECT * FROM batches WHERE tenant_id = ? ORDER BY created_at desc, id desc LIMIT 20`, "idx_batches_tenant_created", []any{DefaultTenantID}},
			{`SELECT * FROM batch_files WHERE tenant_id = ? ORDER BY created_at desc, id desc LIMIT 20`, "idx_batch_files_tenant_created", []any{DefaultTenantID}},
			{`SELECT count(*) FROM batches WHERE tenant_id = ? AND user_id = ?`, "idx_batches_tenant_user", []any{DefaultTenantID, 1}},
		},
		apply: addBatchTenants,
	}
}

// Migration 271 puts every batch and batch file in the default tenant,
// copies every row, leaves the metadata alone and builds the tables the
// entities describe, from every schema a database may come from.
func TestBatchTenantsMigration(t *testing.T) {
	testRebuild(t, batchRebuild())
}
