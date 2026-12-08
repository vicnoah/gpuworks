//go:build linux && dqlite

package cluster

import (
	"database/sql"
	"testing"
)

// What the package's external tests (cluster_test) use to put a Store on
// the production pools and have the gateway refuse its statements for a
// checkpoint (checkpointRefusals).

// RequireDatabaseHelper is requireDatabaseHelper.
func RequireDatabaseHelper(t testing.TB) { requireDatabaseHelper(t) }

// CheckpointRefusals arms the fixture between a Store's pools and the node.
type CheckpointRefusals struct{ r *checkpointRefusals }

// Arm refuses the next times ExecSQL or QuerySQL requests whose text starts
// with prefix (negative: all of them).
func (c CheckpointRefusals) Arm(prefix string, times int) { c.r.arm(sqlPrefix(prefix), times) }

// Disarm forwards everything again.
func (c CheckpointRefusals) Disarm() { c.r.disarm() }

// Refused is how many requests were refused since the last Arm.
func (c CheckpointRefusals) Refused() int { return c.r.refusedCount() }

// CheckpointRefusingPools are the ordinary (with writer admission) and the
// scheduling pool openTransactionSQL builds, on the database name of db,
// both dialled through one fixture.
func CheckpointRefusingPools(t testing.TB, db *Database, name string) (normal, scheduling *sql.DB, refusals CheckpointRefusals) {
	t.Helper()
	r := newCheckpointRefusals()
	return checkpointRefusingPool(t, db, name, r, true), checkpointRefusingPool(t, db, name, r, false), CheckpointRefusals{r}
}
