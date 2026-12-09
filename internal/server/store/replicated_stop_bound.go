package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// ErrStopWriteNotSent is the error of a write a stopping member gave up
// while it waited for a database leader (cluster.ErrStopNotSent): it never
// reached a leader, so it was not made. The next start recovers what it
// would have recorded from the state the cluster holds (ADR 0112, decision
// 9). It is joined with the database client's own error.
var ErrStopWriteNotSent = errors.New("not sent: the member is stopping and found no database leader for the write")

// ErrStopWriteOutcomeUnknown is the error of a write of a stopping member
// whose commit lost its connection or its leader on the round trip: the
// leader may have appended it, and it may still commit, now or when a later
// leader takes office. A caller must neither take it as made nor make it
// again: a write that adds (usage, counters) would then count twice (ADR
// 0112, decision 9). It is joined with the database client's own error.
var ErrStopWriteOutcomeUnknown = errors.New("outcome unknown: the member is stopping and the write's commit lost the database leader; it may still commit")

// stopOutcomes is what a stopping member's pools record about the calls the
// stop gave up, for the one summary the Store logs when it closes.
type stopOutcomes struct {
	begun        atomic.Bool
	notSentWrite atomic.Uint64
	notSentRead  atomic.Uint64
	unknown      atomic.Uint64
}

// classify returns err as a stopping member's caller should see it, and logs
// it. write is a call that writes; committing is a call whose failure may
// come after the leader appended the write (a COMMIT, or a write outside a
// transaction, which commits on its own). Outside a stop, and for any error
// that is the database's own answer, err is returned as it is.
func (g *writerGuard) classify(err error, write, committing bool, statement string) error {
	if g == nil || err == nil || !g.stopped.begun.Load() {
		return err
	}
	log := g.logger()
	switch {
	case errors.Is(err, cluster.ErrStopNotSent):
		if !write {
			g.stopped.notSentRead.Add(1)
			log.Debug("a read of the stopping member was not sent: no database leader before its stop deadline", "statement", statement, "err", err)
			return err
		}
		g.stopped.notSentWrite.Add(1)
		log.Warn("a write of the stopping member was not sent: no database leader before its stop deadline", "statement", statement, "err", err)
		return fmt.Errorf("%w: %w", ErrStopWriteNotSent, err)
	case write && committing && lostOnTheWay(err):
		g.stopped.unknown.Add(1)
		log.Warn("the outcome of a write of the stopping member is unknown: its commit lost the database leader and may still commit", "statement", statement, "err", err)
		return fmt.Errorf("%w: %w", ErrStopWriteOutcomeUnknown, err)
	}
	return err
}

// lostOnTheWay is a failure that says nothing about whether the leader took
// the statement: the connection or the leader went away (the client reports
// a lost leadership as a bad connection), or the caller's context ended
// while it waited for the answer.
func lostOnTheWay(err error) bool {
	var network net.Error
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &network)
}

// reportStop logs, once the Store closes after a stop, how many calls the
// stop gave up, so one line says what the stop did not record.
func (g *writerGuard) reportStop() {
	if g == nil || !g.stopped.begun.Load() {
		return
	}
	writes, reads, unknown := g.stopped.notSentWrite.Load(), g.stopped.notSentRead.Load(), g.stopped.unknown.Load()
	if writes+reads+unknown == 0 {
		return
	}
	g.logger().Warn("the stopping member gave up database calls it could not complete without a database leader", "writes_not_sent", writes, "writes_outcome_unknown", unknown, "reads_not_sent", reads)
}

// BoundForStop begins a requested stop for the Store's replicated pools:
// from the deadline on, a call that waits for a database leader (a leader
// search, or the writer admission queue) is given up, the ones already
// waiting included, and fails with ErrStopWriteNotSent for a write; no
// such wait lasts past end (cluster.StopDeadline). A call on a connection to
// a leader is never cut, so with a majority every write the stop makes is
// made. A member calls it when a requested stop begins, before it stops its
// work. A Store that is not replicated has no such wait and ignores it.
func (s *Store) BoundForStop(deadline, end time.Time) {
	if s == nil || s.storeState == nil || s.writerGuard == nil {
		return
	}
	s.writerGuard.stopped.begun.Store(true)
	pools, _ := rawPools(s.db, s.schedulingDB)
	for _, pool := range pools {
		cluster.BoundConnectsForStop(pool, deadline, end)
	}
}

// StopBegun reports whether BoundForStop has been called: the Store then
// serves no new Run of its member.
func (s *Store) StopBegun() bool {
	return s != nil && s.writerGuard != nil && s.writerGuard.stopped.begun.Load()
}

// stopClassifiedTx is a transaction of a replicated pool whose commit a
// stopping member classifies (writerGuard.classify). Its statements run on
// the connection it began on, which the stop never cuts.
type stopClassifiedTx struct {
	stopBoundTxPool
	guard *writerGuard
	write bool
}

// stopBoundTxPool is what a replicated pool's transaction is: a plain, a
// read-only or a checked one.
type stopBoundTxPool interface {
	gorm.ConnPool
	Commit() error
	Rollback() error
}

func (t *stopClassifiedTx) Commit() error {
	return t.guard.classify(t.stopBoundTxPool.Commit(), t.write, true, "COMMIT")
}

func (g *writerGuard) logger() *slog.Logger {
	if g != nil {
		if log := g.log.Load(); log != nil {
			return log
		}
	}
	return slog.Default()
}
