package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// The node_id indexes of model_files and image_nodes (ADR 0138 decision 9):
// each migration creates its index, which the node deletion searches and
// no statement without its node_id > 0 term uses, runs again without
// effect, and a failure after the index is created leaves neither index
// nor marker.
//
//	go test -tags tenantguard -count=1 -run '^TestNodeChildIndexMigrations$' ./internal/server/store/
func TestNodeChildIndexMigrations(t *testing.T) {
	for _, c := range []struct {
		name, table, index string
		entity             any
	}{
		{"model_files_node_index", "model_files", "idx_model_files_node", &ModelFile{}},
		{"image_nodes_node_index", "image_nodes", "idx_image_nodes_node", &ImageNode{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			open := func(suffix string) *gorm.DB {
				db, err := gorm.Open(sqlite.Open(memdb.DSN(t, c.name+suffix)), &gorm.Config{})
				if err != nil {
					t.Fatal(err)
				}
				if err := db.AutoMigrate(&SchemaMigration{}, c.entity); err != nil {
					t.Fatal(err)
				}
				return db
			}
			has := func(db *gorm.DB) bool {
				t.Helper()
				var n int64
				if err := db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ? AND tbl_name = ?", c.index, c.table).Scan(&n).Error; err != nil {
					t.Fatal(err)
				}
				return n == 1
			}
			m := migrationByName(t, c.name)

			db := open("")
			if err := migrateDB(db, []migration{m}); err != nil {
				t.Fatal(err)
			}
			if !has(db) {
				t.Fatalf("%s was not created", c.index)
			}
			// The index leads with node_id: a deletion of a node's rows
			// searches it instead of reading the table.
			var plan []struct {
				ID, Parent, Notused int
				Detail              string
			}
			explain := func(sql string, vars ...any) string {
				t.Helper()
				plan = nil
				if err := db.Raw("EXPLAIN QUERY PLAN "+sql, vars...).Scan(&plan).Error; err != nil {
					t.Fatal(err)
				}
				var details []string
				for _, step := range plan {
					details = append(details, step.Detail)
				}
				return strings.Join(details, "; ")
			}
			// The node deletion's statement (nodeRowsOf), with its bound
			// values, searches the index.
			del := nodeRowsOf(db.Session(&gorm.Session{DryRun: true}), []uint{1, 2}).Delete(c.entity).Statement
			deletion := explain(del.SQL.String(), del.Vars...)
			if !strings.Contains(deletion, c.index) {
				t.Fatalf("a node deletion does not search %s: %s", c.index, deletion)
			}
			for _, step := range plan {
				if table, whole := scannedTable(step.Detail); whole {
					t.Fatalf("a node deletion still reads %s whole: %s", table, deletion)
				}
			}
			// The index is partial: a statement without the node_id > 0
			// term, such as the deletion before it stated it, keeps the plan
			// it had before the index.
			for _, q := range []struct {
				sql  string
				vars []any
			}{
				{fmt.Sprintf("SELECT id FROM %s WHERE node_id IN (1, 2)", c.table), nil},
				{fmt.Sprintf("SELECT id FROM %s WHERE node_id = ?", c.table), []any{7}},
				{fmt.Sprintf("SELECT id FROM %s WHERE node_id = 0", c.table), nil},
				{fmt.Sprintf("SELECT id FROM %s WHERE node_id <> 0 ORDER BY node_id", c.table), nil},
				{fmt.Sprintf("SELECT node_id, COUNT(*) FROM %s GROUP BY node_id", c.table), nil},
			} {
				if got := explain(q.sql, q.vars...); strings.Contains(got, c.index) {
					t.Fatalf("%s %v uses %s: %s", q.sql, q.vars, c.index, got)
				}
			}
			var marker SchemaMigration
			if err := db.Where("version = ?", m.Version).First(&marker).Error; err != nil || marker.Name != c.name {
				t.Fatalf("marker = %+v err=%v", marker, err)
			}
			if err := migrateDB(db, []migration{m}); err != nil {
				t.Fatalf("second run: %v", err)
			}
			if err := db.Exec("DELETE FROM schema_migrations WHERE version = ?", m.Version).Error; err != nil {
				t.Fatal(err)
			}
			if err := migrateDB(db, []migration{m}); err != nil || !has(db) {
				t.Fatalf("rerun without the marker: err=%v index=%v", err, has(db))
			}

			rollback := open("-rollback")
			want := errors.New("injected failure after the index")
			failing := migration{Version: m.Version, Name: m.Name, Apply: func(tx *gorm.DB) error {
				if err := m.Apply(tx); err != nil {
					return err
				}
				return want
			}}
			if err := applyMigration(rollback, failing); !errors.Is(err, want) {
				t.Fatalf("error = %v", err)
			}
			if has(rollback) {
				t.Fatal("the index survived the failed migration")
			}
			var markers int64
			if err := rollback.Model(&SchemaMigration{}).Where("version = ?", m.Version).Count(&markers).Error; err != nil || markers != 0 {
				t.Fatalf("marker count = %d err=%v", markers, err)
			}
			if err := migrateDB(rollback, []migration{m}); err != nil || !has(rollback) {
				t.Fatalf("restart after the rollback: err=%v index=%v", err, has(rollback))
			}

			// A database without the table (an install that never had it)
			// is left alone.
			bare, err := gorm.Open(sqlite.Open(memdb.DSN(t, c.name+"-bare")), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if err := migrateDB(bare, []migration{m}); err != nil || bare.Migrator().HasTable(c.table) {
				t.Fatalf("missing table: err=%v created=%v", err, bare.Migrator().HasTable(c.table))
			}
		})
	}
}
