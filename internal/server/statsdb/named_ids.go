package statsdb

import (
	"context"
	"fmt"

	"gpuworks.ai/gpuworks/internal/sqliteutil"
)

// idTables are the deployment roll-ups, with each one's time column.
var idTables = []struct{ table, time string }{
	{"quality_hourly", "hour_ms"}, {"quality_daily", "day"},
	{"gpu_time_hourly", "hour_ms"}, {"gpu_time_daily", "day"},
	{"sched_deployment_hourly", "hour_ms"}, {"sched_deployment_daily", "day"},
}

// idColumns are stats.db's columns that name a main-database id: the
// deployment of every roll-up. Each leads an index (idIndexDDL), so
// NamedIDs reads one index edge per table and never scans the file.
var idColumns = func() []sqliteutil.IDColumn {
	out := make([]sqliteutil.IDColumn, 0, len(idTables))
	for _, t := range idTables {
		out = append(out, sqliteutil.IDColumn{Table: t.table, Column: "deployment_id", Into: sqliteutil.IntoDeployment})
	}
	return out
}()

// idIndexDDL creates the indexes NamedIDs reads. They are additive like the
// tenancy record: the schema version stays, and a release that does not
// know them writes the tables as before. Each goes on with the time column,
// so one deployment's range (QualityAcrossTenants, GPUTimeAcrossTenants)
// is one search of it rather than of every row the deployment has.
func idIndexDDL() []string {
	out := make([]string, 0, len(idTables))
	for _, t := range idTables {
		out = append(out, fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %[1]s_deployment ON %[1]s(deployment_id, %[2]s)`, t.table, t.time))
	}
	return out
}

// NamedIDs is the highest deployment id the file's rows name (ADR 0136,
// 后果): the server raises the main database's id sequences to at least it
// before it serves.
func (s *Store) NamedIDs(ctx context.Context) (sqliteutil.NamedIDs, error) {
	return sqliteutil.ReadNamedIDs(ctx, s.reader, idColumns)
}
