package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// stoppingConnector is the native writer pool of a stopping member as the
// Store sees it. While gaveUp is set, every leader search fails as the
// native connector fails one the stop gave up (cluster.ErrStopNotSent joined
// to go-dqlite's no-leader error). Otherwise it connects to the database;
// while loseCommit is set, a commit is applied and its answer then lost, as
// when the leader appended the write and lost its leadership before it
// answered (go-dqlite reports that as a bad connection).
type stoppingConnector struct {
	dsn        string
	drv        driver.Driver
	gaveUp     atomic.Bool
	loseCommit atomic.Bool
}

func (c *stoppingConnector) Connect(context.Context) (driver.Conn, error) {
	if c.gaveUp.Load() {
		return nil, fmt.Errorf("%w: %w", cluster.ErrStopNotSent, errNoAvailableLeader)
	}
	conn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &lossyConn{Conn: conn, lose: &c.loseCommit}, nil
}

func (c *stoppingConnector) Driver() driver.Driver { return c.drv }

type lossyConn struct {
	driver.Conn
	lose *atomic.Bool
}

func (c *lossyConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return lossyTx{Tx: tx, lose: c.lose}, nil
}

func (c *lossyConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

type lossyTx struct {
	driver.Tx
	lose *atomic.Bool
}

func (tx lossyTx) Commit() error {
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	if tx.lose.Load() {
		return driver.ErrBadConn
	}
	return nil
}

// stoppingMember is a replicated Store whose writer pool is stoppingConnector
// and whose writes carry the admission read of a bound member key, as a
// cluster member's do. No connection is kept idle, so each call searches for
// the leader, as once the member's connection to it is gone.
func stoppingMember(t *testing.T) (*Store, *stoppingConnector, *bytes.Buffer) {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "member.db") + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	scheduling, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scheduling.Close() })
	conn := &stoppingConnector{dsn: dsn, drv: scheduling.Driver()}
	normal := sql.OpenDB(conn)
	normal.SetMaxIdleConns(0)
	t.Cleanup(func() { _ = normal.Close() })
	st, err := OpenReplicated(t.Context(), normal, scheduling, bus.New(), RuntimeBackend{})
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("a", 64)
	for _, ddl := range []string{
		"CREATE TABLE cluster_admissions (key_fingerprint TEXT PRIMARY KEY, revoked_at DATETIME)",
		"INSERT INTO cluster_admissions (key_fingerprint) VALUES ('" + key + "')",
		"CREATE TABLE usage (k TEXT PRIMARY KEY)",
	} {
		if err := st.db.Exec(ddl).Error; err != nil {
			t.Fatal(err)
		}
	}
	st.writerGuard.key.Store(&key)
	var logged bytes.Buffer
	st.SetLogger(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return st, conn, &logged
}

func usageRows(t *testing.T, st *Store) int64 {
	t.Helper()
	var n int64
	if err := st.schedulingDB.Raw("SELECT count(*) FROM usage").Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

var stoppingWrites = map[string]func(*Store, string) error{
	"in a transaction": func(st *Store, k string) error {
		return st.db.Transaction(func(tx *gorm.DB) error { return tx.Exec("INSERT INTO usage VALUES (?)", k).Error })
	},
	"outside a transaction": func(st *Store, k string) error {
		return st.db.Exec("INSERT INTO usage VALUES (?)", k).Error
	},
}

// A write whose leader search the stop gave up was never sent: it fails with
// ErrStopWriteNotSent, writes nothing, and is logged as a Warn; a read the
// stop gave up keeps its error and is logged at Debug. Closing the Store
// logs one summary with the counts.
func TestAStoppingMembersWritesWithNoLeaderAreNotSent(t *testing.T) {
	st, conn, logged := stoppingMember(t)
	st.BoundForStop(time.Now(), time.Now().Add(time.Hour))
	conn.gaveUp.Store(true)
	for name, write := range stoppingWrites {
		err := write(st, name)
		if !errors.Is(err, ErrStopWriteNotSent) || !errors.Is(err, cluster.ErrStopNotSent) {
			t.Fatalf("a write %s with no leader returned %v, want ErrStopWriteNotSent", name, err)
		}
		if errors.Is(err, ErrStopWriteOutcomeUnknown) {
			t.Fatalf("a write never sent was reported with an unknown outcome: %v", err)
		}
	}
	var n int64
	err := st.db.Raw("SELECT count(*) FROM usage").Scan(&n).Error
	if !errors.Is(err, cluster.ErrStopNotSent) || errors.Is(err, ErrStopWriteNotSent) {
		t.Fatalf("a read with no leader returned %v, want the stop's not-sent error, not a write's", err)
	}
	conn.gaveUp.Store(false)
	if got := usageRows(t, st); got != 0 {
		t.Fatalf("writes never sent wrote %d rows", got)
	}
	lines := logged.String()
	if got := strings.Count(lines, `level=WARN msg="a write of the stopping member was not sent`); got != len(stoppingWrites) {
		t.Fatalf("%d not-sent write warnings, want %d:\n%s", got, len(stoppingWrites), lines)
	}
	if !strings.Contains(lines, `level=DEBUG msg="a read of the stopping member was not sent`) || strings.Contains(lines, `level=WARN msg="a read`) {
		t.Fatalf("a read the stop gave up is not logged at Debug only:\n%s", lines)
	}
	logged.Reset()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), "level=WARN") || !strings.Contains(logged.String(), "writes_not_sent=2 writes_outcome_unknown=0 reads_not_sent=1") {
		t.Fatalf("closing the Store did not log the stop's summary:\n%s", logged.String())
	}
}

// A write whose commit lost its leader on the round trip may have been made,
// so it is reported as ErrStopWriteOutcomeUnknown, never as not sent; here
// the commit was in fact applied, which is why it must not be made again.
// Outside a stop the same failure is returned as it is.
func TestAStoppingMembersWriteWhoseCommitLostTheLeaderHasAnUnknownOutcome(t *testing.T) {
	st, conn, logged := stoppingMember(t)
	conn.loseCommit.Store(true)
	for name, write := range stoppingWrites {
		err := write(st, "before "+name)
		if !errors.Is(err, driver.ErrBadConn) || errors.Is(err, ErrStopWriteOutcomeUnknown) {
			t.Fatalf("a lost commit %s outside a stop returned %v, want the client's error as it is", name, err)
		}
	}
	st.BoundForStop(time.Now(), time.Now().Add(time.Hour))
	before := usageRows(t, st)
	for name, write := range stoppingWrites {
		err := write(st, name)
		if !errors.Is(err, ErrStopWriteOutcomeUnknown) || errors.Is(err, ErrStopWriteNotSent) {
			t.Fatalf("a lost commit %s during the stop returned %v, want ErrStopWriteOutcomeUnknown only", name, err)
		}
	}
	if got := usageRows(t, st); got != before+int64(len(stoppingWrites)) {
		t.Fatalf("rows %d -> %d: the lost commits were applied, as an unknown outcome allows", before, got)
	}
	if got := strings.Count(logged.String(), `level=WARN msg="the outcome of a write of the stopping member is unknown`); got != len(stoppingWrites) {
		t.Fatalf("%d unknown-outcome warnings, want %d:\n%s", got, len(stoppingWrites), logged.String())
	}
}

// During the stop, with a leader, a write is made and a refusal by the
// database is returned as it is: the stop labels only what it gave up or
// what lost its leader.
func TestAStoppingMembersWritesWithALeaderKeepTheirOwnResults(t *testing.T) {
	st, _, logged := stoppingMember(t)
	st.BoundForStop(time.Now().Add(-time.Minute), time.Now().Add(time.Hour))
	for name, write := range stoppingWrites {
		if err := write(st, name); err != nil {
			t.Fatalf("a write %s with a leader during the stop: %v", name, err)
		}
		err := write(st, name)
		if err == nil || errors.Is(err, ErrStopWriteNotSent) || errors.Is(err, ErrStopWriteOutcomeUnknown) {
			t.Fatalf("a duplicate key %s during the stop returned %v, want the database's refusal as it is", name, err)
		}
	}
	if got := usageRows(t, st); got != int64(len(stoppingWrites)) {
		t.Fatalf("rows %d, want %d", got, len(stoppingWrites))
	}
	if strings.Contains(logged.String(), "stopping member") {
		t.Fatalf("writes with a leader were logged as given up:\n%s", logged.String())
	}
	logged.Reset()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logged.String(), "gave up") {
		t.Fatalf("a stop that gave nothing up logged a summary:\n%s", logged.String())
	}
}

// StopBegun is what refuses a stopped member a second Run.
func TestStopBegunIsSetByBoundForStopOnly(t *testing.T) {
	st, _, _ := stoppingMember(t)
	if st.StopBegun() {
		t.Fatal("a store that never stopped reports a stop")
	}
	st.BoundForStop(time.Now(), time.Now().Add(time.Hour))
	if !st.StopBegun() {
		t.Fatal("BoundForStop did not record the stop")
	}
	var none *Store
	none.BoundForStop(time.Now(), time.Now())
	if none.StopBegun() {
		t.Fatal("a nil store reports a stop")
	}
}
