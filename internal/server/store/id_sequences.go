package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/sqliteutil"
)

// ErrIDNotSequenced is a table RaiseIDSequences must raise whose ids no
// AUTOINCREMENT sequence gives out: nothing could keep it from giving an id
// out again, so the start stops instead (ADR 0136, 后果).
var ErrIDNotSequenced = errors.New("the table's ids are not given out by an AUTOINCREMENT sequence")

// idSequences are the tables whose ids the standalone data files name, with
// the NamedIDs field that names each.
var idSequences = []struct {
	table string
	floor func(sqliteutil.NamedIDs) int64
}{
	{"deployments", func(n sqliteutil.NamedIDs) int64 { return n.Deployment }},
	{"api_keys", func(n sqliteutil.NamedIDs) int64 { return n.APIKey }},
	{"users", func(n sqliteutil.NamedIDs) int64 { return n.User }},
}

// RaiseIDSequences raises the id sequence of deployments, API keys and
// accounts to at least the ids floor names, so none of those ids is given
// out again (ADR 0136, 后果): a restore from a snapshot puts the sequences
// back, while the standalone files that name the ids are not in it. The
// sequences that are already high enough are left alone; when none is
// below, nothing is written. raised names the tables it raised. The raise is
// one write transaction through the store's writer, so in a cluster it goes
// to the leader like every other write.
func (s *Store) RaiseIDSequences(ctx context.Context, floor sqliteutil.NamedIDs) (raised []string, err error) {
	for _, q := range idSequences {
		if err := checkSequenced(s.db.WithContext(ctx), q.table); err != nil {
			return nil, err
		}
	}
	below, err := sequencesBelow(s.db.WithContext(ctx), floor)
	if err != nil || len(below) == 0 {
		return nil, err
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		raised = raised[:0]
		for _, q := range idSequences {
			to := q.floor(floor)
			if to <= 0 {
				continue
			}
			res := tx.Exec(`UPDATE sqlite_sequence SET seq = ? WHERE name = ? AND seq < ?`, to, q.table, to)
			if res.Error != nil {
				return fmt.Errorf("raise the id sequence of %s: %w", q.table, res.Error)
			}
			if res.RowsAffected > 0 {
				raised = append(raised, q.table)
				continue
			}
			// A table that never had a row has no sequence row yet.
			res = tx.Exec(`INSERT INTO sqlite_sequence (name, seq) SELECT ?, ? WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = ?)`, q.table, to, q.table)
			if res.Error != nil {
				return fmt.Errorf("raise the id sequence of %s: %w", q.table, res.Error)
			}
			if res.RowsAffected > 0 {
				raised = append(raised, q.table)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return raised, nil
}

// checkSequenced refuses a table whose ids are not AUTOINCREMENT: a plain
// rowid id takes max+1, which no sequence row can raise.
func checkSequenced(db *gorm.DB, table string) error {
	var ddl []string
	if err := db.Raw(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&ddl).Error; err != nil {
		return fmt.Errorf("read the schema of %s: %w", table, err)
	}
	if len(ddl) == 0 || !strings.Contains(strings.ToUpper(ddl[0]), "AUTOINCREMENT") {
		return fmt.Errorf("%s: %w", table, ErrIDNotSequenced)
	}
	return nil
}

// sequencesBelow names the tables whose sequence is below floor's id, read
// without a write transaction so that a start with nothing to raise writes
// nothing.
func sequencesBelow(db *gorm.DB, floor sqliteutil.NamedIDs) ([]string, error) {
	var below []string
	for _, q := range idSequences {
		to := q.floor(floor)
		if to <= 0 {
			continue
		}
		var seq []int64
		if err := db.Raw(`SELECT seq FROM sqlite_sequence WHERE name = ?`, q.table).Scan(&seq).Error; err != nil {
			return nil, fmt.Errorf("read the id sequence of %s: %w", q.table, err)
		}
		if len(seq) == 0 || seq[0] < to {
			below = append(below, q.table)
		}
	}
	return below, nil
}
