package uxstore

import (
	"context"
	"database/sql"
	"fmt"

	"gpuworks.ai/gpuworks/internal/sqliteutil"
)

// dayIDColumns are one day's columns that name a main-database id. Each
// leads an index or the primary key (partitionDDL), so NamedIDs reads one
// index edge per table.
func dayIDColumns(day string) []sqliteutil.IDColumn {
	req := reqPrefix + day
	return []sqliteutil.IDColumn{
		{Table: req, Column: "deployment_id", Into: sqliteutil.IntoDeployment},
		{Table: req, Column: "api_key_id", Into: sqliteutil.IntoAPIKey},
		{Table: req, Column: "user_id", Into: sqliteutil.IntoUser},
		{Table: gridPrefix + day, Column: "deployment_id", Into: sqliteutil.IntoDeployment},
		{Table: cntPrefix + day, Column: "deployment_id", Into: sqliteutil.IntoDeployment},
		{Table: latPrefix + day, Column: "deployment_id", Into: sqliteutil.IntoDeployment},
	}
}

// NamedIDs is the highest deployment, API key and account id the file's
// rows name (ADR 0136, 后果): the server raises the main database's id
// sequences to at least them before it serves. It reads in one read
// transaction, so a day retention drops meanwhile is either read whole or
// not listed.
func (s *Store) NamedIDs(ctx context.Context) (out sqliteutil.NamedIDs, err error) {
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, fmt.Errorf("read the ids the requests name: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	days, err := listDays(tx)
	if err != nil {
		return out, fmt.Errorf("list partitions: %w", err)
	}
	tables, err := tablesOf(tx)
	if err != nil {
		return out, fmt.Errorf("list partitions: %w", err)
	}
	var cols []sqliteutil.IDColumn
	for _, d := range days {
		for _, c := range dayIDColumns(d) {
			// Open completes every day it finds (initWriter); a table is
			// missing only from a file a rollback wrote meanwhile.
			if _, ok := tables[c.Table]; ok {
				cols = append(cols, c)
			}
		}
	}
	return sqliteutil.ReadNamedIDs(ctx, tx, cols)
}

// tablesOf is the set of the file's tables.
func tablesOf(db queryer) (map[string]struct{}, error) {
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = struct{}{}
	}
	return out, rows.Err()
}
