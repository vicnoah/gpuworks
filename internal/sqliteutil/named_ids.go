package sqliteutil

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// NamedIDs are the highest ids of the main database's rows that a
// standalone data file (ux.db, stats.db) names: deployments, API keys and
// accounts, 0 for none. The main database never gives such an id out again
// after a restore from an older snapshot (ADR 0136, 后果): at serve open
// its id sequences are raised to at least these (store.RaiseIDSequences).
// They are read from the files' rows, not recorded beside them, so they are
// exact whatever the server did since and however it stopped; an id no
// surviving row names is harmless to give out again.
type NamedIDs struct {
	Deployment, APIKey, User int64
}

// Max is the higher of n and o, per id.
func (n NamedIDs) Max(o NamedIDs) NamedIDs {
	return NamedIDs{Deployment: max(n.Deployment, o.Deployment), APIKey: max(n.APIKey, o.APIKey), User: max(n.User, o.User)}
}

// IDColumn is one table's column that names a main-database id; each has
// an index whose first column it is, so its MAX is one index lookup.
type IDColumn struct {
	Table, Column string
	// Into says which of NamedIDs the column names.
	Into func(n *NamedIDs) *int64
}

// The NamedIDs fields, for IDColumn.Into.
var (
	IntoDeployment = func(n *NamedIDs) *int64 { return &n.Deployment }
	IntoAPIKey     = func(n *NamedIDs) *int64 { return &n.APIKey }
	IntoUser       = func(n *NamedIDs) *int64 { return &n.User }
)

// RowQueryer is a *sql.DB, *sql.Conn or *sql.Tx.
type RowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ReadNamedIDs is the highest id each of cols holds, combined into NamedIDs.
// A file whose tables come and go (ux.db drops a day by retention) reads
// them in one read transaction, so every table it lists is still there.
func ReadNamedIDs(ctx context.Context, db RowQueryer, cols []IDColumn) (NamedIDs, error) {
	var out NamedIDs
	for _, c := range cols {
		var v sql.NullInt64
		if err := db.QueryRowContext(ctx, MaxIDQuery(c)).Scan(&v); err != nil {
			return NamedIDs{}, fmt.Errorf("read the highest %s of %s: %w", c.Column, c.Table, err)
		}
		if p := c.Into(&out); v.Int64 > *p {
			*p = v.Int64
		}
	}
	return out, nil
}

// MaxIDQuery is the statement ReadNamedIDs reads c with; tests check its
// plan is an index search, never a scan.
func MaxIDQuery(c IDColumn) string {
	return `SELECT MAX(` + c.Column + `) FROM "` + strings.ReplaceAll(c.Table, `"`, `""`) + `"`
}
