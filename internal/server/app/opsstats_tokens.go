package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/metering"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The token usage write-out of this process as a metering writer (ADR 0103
// decision 2): every minute, empty or not, on its own worker (usage_flush,
// refinement 8.4), so a slow roll-up or retention pass of ops_statistics
// never keeps it from writing long enough to be taken for stopped.

// unresolvedWarnAfter is how old the oldest write of unknown outcome gets
// before the log says so: writes are kept, never capped (ADR 0103
// refinement 8.8), so this is how an operator notices.
const unresolvedWarnAfter = 10 * time.Minute

// tokenWriteFirstTime bounds the write that registers the writer when
// business starts: a database that does not answer in time leaves it to
// the first minute's write.
const tokenWriteFirstTime = 10 * time.Second

// tokenWriter is this process as a metering writer: its row's id, the last
// stamp it tried and the writes whose outcome it does not know yet.
type tokenWriter struct {
	id string
	// write is Store.FlushTokenUsage; tests put a failing one in its place.
	write func(context.Context, store.TokenFlush) (store.TokenFlushResult, error)

	// mu orders the writes: the usage_flush worker's, the one before the
	// leader rolls a day up, and the final ones.
	mu sync.Mutex
	// member is the cluster member this process runs on (0 on a server
	// that is no member), read at each write; it only tells rows apart.
	member    func() int64
	lastStamp int64
	// pending are the writes that failed after asking for their commit,
	// oldest first: the next write tells from the writer's row which of
	// them committed (store.FlushTokenUsage).
	pending []store.PendingUsage
	// pendingSince is when the oldest pending write was made; warned is
	// whether the log has said it is older than unresolvedWarnAfter.
	pendingSince time.Time
	warned       bool
	// rowSeen is whether a write succeeded since this process started, so
	// its row existed (store.TokenFlush.RowSeen).
	rowSeen bool
	// finalGivenUp is set once a requested stop gave this writer's final
	// write up as not sent (store.ErrStopWriteNotSent): the stop's later
	// final flushes do not make it again (ADR 0112 decision 9). The store
	// answers that error only once its stop has begun (store.StopBegun),
	// which is never taken back, and a member whose store has begun to
	// stop is refused another run, so the flag never outlives the stop it
	// belongs to.
	finalGivenUp bool
}

func newTokenWriter(st *store.Store) *tokenWriter {
	var id [16]byte
	_, _ = rand.Read(id[:]) // never fails (crypto/rand)
	return &tokenWriter{id: hex.EncodeToString(id[:]), write: st.FlushTokenUsage, member: func() int64 { return 0 }}
}

// startTokenWrites is the first write of a business start, made before the
// gateway takes requests: it registers this process's row, so an hour stays
// open until this process has written it. member names the cluster member
// for this and every later write.
func (o *opsStats) startTokenWrites(ctx context.Context, member func() int64) {
	o.tokens.mu.Lock()
	o.tokens.member = member
	o.tokens.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, tokenWriteFirstTime)
	defer cancel()
	if err := o.flushUsage(ctx, false); err != nil {
		o.log.Warn("token usage writer not registered; the next write tries again", "err", err)
	}
}

// runTokenWrites writes the token usage every usageFlushEvery until ctx
// ends; the last write, which marks the writer done, is finalFlush's.
func (o *opsStats) runTokenWrites(ctx context.Context) {
	tick := time.NewTicker(usageFlushEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if ctx.Err() != nil {
				return
			}
			if err := o.flushUsage(ctx, false); err != nil {
				o.log.Warn("token usage flush failed; kept for the next one", "err", err)
			}
		}
	}
}

// flushUsage writes the token usage delta with this process's writer row,
// empty or not. A write that failed before its commit gives its delta back
// to the accumulator; one whose outcome is unknown keeps it pending, for the
// next write to add or leave out. final marks the writer done.
//
// A stop makes its final flush several times (the loop's end, the request
// sinks' flush, the close). Once the stop gave a final write up as not sent,
// the later ones return without a write: a stop does not make again a
// write it gave up (ADR 0112 decision 9), and each would wait for a
// database leader again. What the accumulator holds
// then is lost with the process, as the given-up write's delta is. The
// writer's lock orders final flushes that overlap, so the ones behind the
// given-up write see it. Any other failure, and a final write that
// succeeded, leave the next final flush to write.
func (o *opsStats) flushUsage(ctx context.Context, final bool) error {
	w := o.tokens
	w.mu.Lock()
	defer w.mu.Unlock()
	if final && w.finalGivenUp {
		return nil
	}
	// The watermark follows when the delta was taken: a request that ends
	// after this goes into the next one.
	started := o.now()
	delta := o.requests.TakeUsage()
	stamp := metering.NextStamp(started.UnixMilli(), w.lastStamp)
	w.lastStamp = stamp
	// A failed write reports the rows it tried and no late ones.
	rows, late := len(delta), 0
	out, err := w.write(ctx, store.TokenFlush{
		Writer: w.id, MemberID: w.member(), AtMS: started.UnixMilli(), Stamp: stamp,
		Delta: delta, Pending: w.pending, Final: final, RowSeen: w.rowSeen,
	})
	switch {
	case err == nil:
		w.pending, w.rowSeen = nil, true
		rows, late = out.Rows, out.LateRows
		if out.Dropped > 0 {
			o.log.Warn("token usage writes of unknown outcome dropped: this writer's row was forgotten, so whether they committed cannot be told",
				"dropped_writes", out.Dropped, "dropped_rows", out.DroppedRows, "requests", out.DroppedRequests,
				"recorded_hour", time.UnixMilli(out.DroppedRecordedHourMS).UTC())
		}
	case errors.Is(err, store.ErrTokenWriteRolledBack):
		o.requests.GiveBackUsage(delta)
		if final && errors.Is(err, store.ErrStopWriteNotSent) {
			w.finalGivenUp = true
		}
	case len(delta) > 0:
		if len(w.pending) == 0 {
			w.pendingSince = started
		}
		w.pending = append(w.pending, store.PendingUsage{Stamp: stamp, Delta: delta})
	}
	var since time.Time
	if len(w.pending) == 0 {
		w.pendingSince, w.warned = time.Time{}, false
	} else {
		since = w.pendingSince
		if !w.warned && o.now().Sub(since) > unresolvedWarnAfter {
			w.warned = true
			o.log.Warn("token usage writes of unknown outcome are kept until a write succeeds",
				"unresolved_writes", len(w.pending), "since", since.UTC())
		}
	}
	o.mu.Lock()
	o.last.unresolvedWrites, o.last.unresolvedSince = len(w.pending), since
	o.last.flushAt, o.last.flushRows, o.last.flushMS = o.now(), rows, o.now().Sub(started).Milliseconds()
	o.last.flushErr = errText(err)
	o.last.lateRows += int64(late)
	o.mu.Unlock()
	return err
}
