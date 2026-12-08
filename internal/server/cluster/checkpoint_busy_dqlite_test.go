//go:build linux && dqlite

package cluster

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/canonical/go-dqlite/v3/client"
	dqlitedriver "github.com/canonical/go-dqlite/v3/driver"

	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// GWKS-767: the native gateway refuses a statement with SQLITE_BUSY
// "checkpoint in progress" before running it while its checkpoint lock is
// held. Every statement of the native pools, BEGIN and COMMIT included, is
// sent again until the gateway takes it.
//
// GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 GPUWORKS_DQLITE_CLIENT=upstream CGO_ENABLED=0 go test -tags dqlite,nosqlite3 -run 'Checkpoint' ./internal/server/cluster/
func TestNativeStatementsWaitOutACheckpointRefusal(t *testing.T) {
	requireDatabaseHelper(t)
	db := contentionDatabase(t)
	refusals := newCheckpointRefusals()
	admitted := checkpointRefusingPool(t, db, "contention.db", refusals, true)
	plain := checkpointRefusingPool(t, db, "contention.db", refusals, false)
	const insert = "INSERT INTO contention (id) VALUES (?)"

	// An admitted transaction begins owning the writer (BEGIN IMMEDIATE); a
	// plain one goes through the SDK's own BEGIN.
	inTransaction := func(pool *sql.DB, id int) error {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		begin := pool.BeginTx
		if pool == admitted {
			begin = func(ctx context.Context, options *sql.TxOptions) (*sql.Tx, error) {
				return BeginWriterTransaction(ctx, pool, options)
			}
		}
		tx, err := begin(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, insert, id); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}
	cases := []struct {
		name      string
		match     func(byte, string) bool
		statement string
		write     func(id int) error
	}{
		{"BEGIN IMMEDIATE of an admitted transaction", sqlPrefix("BEGIN IMMEDIATE"), "BEGIN IMMEDIATE",
			func(id int) error { return inTransaction(admitted, id) }},
		{"BEGIN of a transaction without admission", sqlPrefix("BEGIN"), "BEGIN",
			func(id int) error { return inTransaction(plain, id) }},
		{"a statement inside a transaction", sqlPrefix(insert), insert,
			func(id int) error { return inTransaction(admitted, id) }},
		{"COMMIT", sqlPrefix("COMMIT"), "COMMIT",
			func(id int) error { return inTransaction(admitted, id) }},
		{"a statement outside a transaction", sqlPrefix(insert), insert,
			func(id int) error { _, err := admitted.ExecContext(t.Context(), insert, id); return err }},
		{"a prepared statement's run", func(kind byte, _ string) bool { return kind == wireRequestExec }, "",
			func(id int) error {
				stmt, err := admitted.PrepareContext(t.Context(), insert)
				if err != nil {
					return err
				}
				defer stmt.Close()
				_, err = stmt.ExecContext(t.Context(), id)
				return err
			}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := 100 + i
			before := refusals.forwardedCount(tc.statement)
			refusals.arm(tc.match, 3)
			defer refusals.disarm()
			if err := tc.write(id); err != nil {
				t.Fatalf("write refused three times for a checkpoint failed: %v", err)
			}
			if got := refusals.refusedCount(); got != 3 {
				t.Fatalf("refused %d times, want 3", got)
			}
			if tc.statement != "" {
				if got := refusals.forwardedCount(tc.statement) - before; got != 1 {
					t.Fatalf("the node received %q %d times, want once", tc.statement, got)
				}
			}
			var count int
			if err := db.SQL.QueryRowContext(t.Context(), "SELECT count(*) FROM contention WHERE id = ?", id).Scan(&count); err != nil || count != 1 {
				t.Fatalf("row %d: count=%d err=%v, want written once", id, count, err)
			}
		})
	}

	t.Run("a prepared query's run", func(t *testing.T) {
		stmt, err := plain.PrepareContext(t.Context(), "SELECT count(*) FROM contention")
		if err != nil {
			t.Fatal(err)
		}
		defer stmt.Close()
		refusals.arm(func(kind byte, _ string) bool { return kind == wireRequestQuery }, 3)
		defer refusals.disarm()
		var count int
		if err := stmt.QueryRowContext(t.Context()).Scan(&count); err != nil {
			t.Fatalf("prepared query refused three times for a checkpoint failed: %v", err)
		}
		if refusals.refusedCount() != 3 || count != len(cases) {
			t.Fatalf("refused=%d count=%d", refusals.refusedCount(), count)
		}
	})

	t.Run("a query", func(t *testing.T) {
		refusals.arm(sqlPrefix("SELECT count(*)"), 3)
		defer refusals.disarm()
		var count int
		if err := plain.QueryRowContext(t.Context(), "SELECT count(*) FROM contention").Scan(&count); err != nil {
			t.Fatalf("query refused three times for a checkpoint failed: %v", err)
		}
		if refusals.refusedCount() != 3 || count != len(cases) {
			t.Fatalf("refused=%d count=%d", refusals.refusedCount(), count)
		}
	})
}

// The quorum read pools (openQuorumSQL), which the store reads a quorum
// snapshot through, send their statements past a checkpoint too: the read
// transaction's BEGIN, its query and its COMMIT.
func TestQuorumReadsWaitOutACheckpointRefusal(t *testing.T) {
	requireDatabaseHelper(t)
	db := contentionDatabase(t)
	if _, err := db.SQL.ExecContext(t.Context(), "INSERT INTO contention (id) VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	refusals := newCheckpointRefusals()
	seeds := client.NewInmemNodeStore()
	if err := seeds.Set(t.Context(), []client.NodeInfo{{ID: db.ID, Address: db.Address}}); err != nil {
		t.Fatal(err)
	}
	native, err := dqlitedriver.New(seeds, dqlitedriver.WithDialFunc(refusals.dial))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{"BEGIN", "SELECT", "COMMIT"} {
		t.Run(statement, func(t *testing.T) {
			connector, err := native.OpenConnector("contention.db")
			if err != nil {
				t.Fatal(err)
			}
			pool, cleanup, err := openQuorumSQL(t.Context(), connector)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := cleanup(); err != nil {
					t.Error(err)
				}
			}()
			refusals.arm(sqlPrefix(statement), 3)
			defer refusals.disarm()
			tx, err := pool.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatalf("BEGIN: %v", err)
			}
			var count int
			if err := tx.QueryRowContext(t.Context(), "SELECT count(*) FROM contention").Scan(&count); err != nil {
				_ = tx.Rollback()
				t.Fatalf("SELECT: %v", err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatalf("COMMIT: %v", err)
			}
			if count != 1 || refusals.refusedCount() != 3 {
				t.Fatalf("count=%d refused=%d", count, refusals.refusedCount())
			}
		})
	}
}

// Past the tier's limit the caller hears CLUSTER_DATABASE_CHECKPOINT_BUSY,
// which still carries the gateway's answer. A COMMIT refused that long did
// not commit, and the connection it was refused on is not used again.
func TestCheckpointRefusalPastTheLimitIsCoded(t *testing.T) {
	requireDatabaseHelper(t)
	shortenCheckpointWait(t, 200*time.Millisecond)
	db := contentionDatabase(t)
	refusals := newCheckpointRefusals()
	pool := checkpointRefusingPool(t, db, "contention.db", refusals, true)

	refusals.arm(sqlPrefix("COMMIT"), -1)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tx, err := BeginWriterTransaction(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO contention (id) VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = tx.Commit()
	elapsed := time.Since(start)
	assertCheckpointBusy(t, err, "COMMIT", 200*time.Millisecond)
	if elapsed > 2*time.Second {
		t.Fatalf("the commit gave up after %s, past its 200 ms limit", elapsed)
	}
	if refusals.forwardedCount("COMMIT") != 0 {
		t.Fatal("a refused COMMIT reached the node")
	}
	refusals.disarm()
	assertContentionRows(t, db.SQL, 0)

	// The writer queue was released and the next transaction commits.
	tx, err = BeginWriterTransaction(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO contention (id) VALUES (2)"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	assertContentionRows(t, db.SQL, 1)

	// A statement inside a transaction refused past the limit leaves the
	// transaction open: its owner rolls it back.
	refusals.arm(sqlPrefix("INSERT"), -1)
	tx, err = BeginWriterTransaction(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO contention (id) VALUES (3)")
	assertCheckpointBusy(t, err, "INSERT", 200*time.Millisecond)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	refusals.disarm()
	assertContentionRows(t, db.SQL, 1)
}

// The caller's context ends the wait at once, whatever the limit.
func TestCheckpointRefusalWaitEndsWithTheContext(t *testing.T) {
	requireDatabaseHelper(t)
	shortenCheckpointWait(t, time.Minute)
	db := contentionDatabase(t)
	refusals := newCheckpointRefusals()
	pool := checkpointRefusingPool(t, db, "contention.db", refusals, true)
	if err := pool.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	refusals.arm(sqlPrefix("INSERT"), -1)
	defer refusals.disarm()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := pool.ExecContext(ctx, "INSERT INTO contention (id) VALUES (1)")
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("the wait ended %s after the call began, long after its context", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context's deadline", err)
	}
	var product *messages.ProductError
	if errors.As(err, &product) {
		t.Fatalf("a canceled wait was reported as %s", product.Code())
	}
	if refusals.refusedCount() < 2 {
		t.Fatalf("refused %d times: the statement was not sent again before the context ended", refusals.refusedCount())
	}
	refusals.disarm()
	assertContentionRows(t, db.SQL, 0)
}

// A stopping member's deadline bounds only waits for a leader (ADR 0112,
// decision 9). A statement refused for a checkpoint is on a connection to
// the leader: the stop does not cut its wait, which ends when the gateway
// takes the statement, or at its own limit, never as not sent.
func TestStopDeadlineDoesNotCutACheckpointWait(t *testing.T) {
	requireDatabaseHelper(t)
	shortenCheckpointWait(t, 400*time.Millisecond)
	db := contentionDatabase(t)
	refusals := newCheckpointRefusals()
	pool := checkpointRefusingPool(t, db, "contention.db", refusals, true)
	if err := pool.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	BoundConnectsForStop(pool, time.Now().Add(-time.Minute), time.Now().Add(time.Hour))

	refusals.arm(sqlPrefix("COMMIT"), 5)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tx, err := BeginWriterTransaction(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO contention (id) VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("a stopping member's commit refused for a checkpoint was not made: %v", err)
	}
	assertContentionRows(t, db.SQL, 1)

	refusals.arm(sqlPrefix("INSERT"), -1)
	_, err = pool.ExecContext(ctx, "INSERT INTO contention (id) VALUES (2)")
	assertCheckpointBusy(t, err, "INSERT", 400*time.Millisecond)
	if errors.Is(err, ErrStopNotSent) {
		t.Fatalf("a statement on a connection to the leader was reported not sent: %v", err)
	}
	refusals.disarm()
	assertContentionRows(t, db.SQL, 1)
}

// Only the gateway's refusal before running a statement is sent again. A
// busy answer from a statement that ran (the writer held past the node's
// busy timeout, a stale snapshot, SQLite's own WAL recovery) is returned as
// it is, after one send.
func TestOtherBusyAnswersAreNotSentAgain(t *testing.T) {
	requireDatabaseHelper(t)
	db := contentionDatabase(t)
	refusals := newCheckpointRefusals()
	pool := checkpointRefusingPool(t, db, "contention.db", refusals, true)
	for _, answer := range []struct {
		code    uint64
		message string
	}{
		{dqlitedriver.ErrBusy, "database is locked"},
		{dqlitedriver.ErrBusyRecovery, checkpointRefusalMessage},
		{dqlitedriver.ErrBusySnapshot, "database is locked"},
	} {
		refusals.armWith(sqlPrefix("INSERT"), -1, answer.code, answer.message)
		_, err := pool.ExecContext(t.Context(), "INSERT INTO contention (id) VALUES (1)")
		var native dqlitedriver.Error
		if !errors.As(err, &native) || uint64(native.Code) != answer.code || native.Message != answer.message {
			t.Fatalf("answer %d %q: err = %v, want it as it is", answer.code, answer.message, err)
		}
		if got := refusals.refusedCount(); got != 1 {
			t.Fatalf("answer %d %q was sent %d times, want once", answer.code, answer.message, got)
		}
		var product *messages.ProductError
		if errors.As(err, &product) {
			t.Fatalf("answer %d %q was reported as %s", answer.code, answer.message, product.Code())
		}
	}
	refusals.disarm()
	assertContentionRows(t, db.SQL, 0)
}

// The limit follows the tier: a follower's longest wait before it
// campaigns, never less than a second.
func TestCheckpointWaitLimitFollowsTheStorageTier(t *testing.T) {
	slowest, err := storagetier.SlowStorage.WithLatency(storagetier.MaxLatency)
	if err != nil {
		t.Fatal(err)
	}
	for tier, want := range map[storagetier.Tier]time.Duration{
		storagetier.Standard:    time.Second,
		storagetier.SlowStorage: 1500 * time.Millisecond,
		slowest:                 6 * time.Second,
	} {
		if got := checkpointWaitLimitFor(tier); got != want {
			t.Errorf("%s: limit %s, want %s", tier, got, want)
		}
	}
}

func TestCheckpointRefusalNamesOnlyTheStatement(t *testing.T) {
	for query, want := range map[string]string{
		"COMMIT":                            "COMMIT",
		"BEGIN IMMEDIATE":                   "BEGIN",
		"  insert into t values ('secret')": "INSERT",
		"UPDATE `deployments` SET `x`=? WHERE id=?": "UPDATE",
		"(SELECT 1)": "SELECT",
		"":           "",
	} {
		if got := statementName(query); got != want {
			t.Errorf("statementName(%q) = %q, want %q", query, got, want)
		}
	}
}

func shortenCheckpointWait(t *testing.T, limit time.Duration) {
	t.Helper()
	previous := checkpointWaitLimit
	checkpointWaitLimit = func() time.Duration { return limit }
	t.Cleanup(func() { checkpointWaitLimit = previous })
}

func assertCheckpointBusy(t *testing.T, err error, statement string, limit time.Duration) {
	t.Helper()
	var product *messages.ProductError
	if !errors.As(err, &product) || product.Code() != messages.ErrorClusterDatabaseCheckpointBusy {
		t.Fatalf("err = %v, want %s", err, messages.ErrorClusterDatabaseCheckpointBusy)
	}
	params := product.Params()
	if params["statement"] != statement {
		t.Fatalf("statement = %v, want %q", params["statement"], statement)
	}
	if attempts, _ := params["attempts"].(int); attempts < 2 {
		t.Fatalf("attempts = %v, want the statement sent again", params["attempts"])
	}
	if waited, _ := params["waited_ms"].(int64); waited < limit.Milliseconds() {
		t.Fatalf("waited_ms = %v, want at least the %s limit", params["waited_ms"], limit)
	}
	var native dqlitedriver.Error
	if !errors.As(err, &native) || native.Code != dqlitedriver.ErrBusy || native.Message != checkpointRefusalMessage {
		t.Fatalf("the coded error does not carry the gateway's answer: %v", err)
	}
}
