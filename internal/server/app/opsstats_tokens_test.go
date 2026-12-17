package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestTokenWrites' ./internal/server/app/

// tokenRequests is the requests of every usage hour row, summed.
func tokenRequests(t *testing.T, st *store.Store) int64 {
	t.Helper()
	var sum int64
	for _, r := range usageRows(t, st) {
		sum += r.Requests
	}
	return sum
}

// The first write of a business start registers this process's writer row
// with its member before any request, and the member is asked again at
// each write.
func TestTokenWritesRegisterTheWriterBeforeAnyRequest(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 30, 0, time.UTC)
	ops, st, _ := newTestOpsStats(t, &now)
	ctx := context.Background()
	member := int64(7)
	ops.startTokenWrites(ctx, func() int64 { return member })
	writers, err := st.MeteringWriters(ctx)
	if err != nil || len(writers) != 1 {
		t.Fatalf("writers = %+v, %v", writers, err)
	}
	// Half a minute into 10:00 a 9:00 request may still be on its way.
	if w := writers[0]; w.ID != ops.tokens.id || len(w.ID) != 32 || w.MemberID != 7 || w.LastFlushMS != now.UnixMilli() || w.FlushedThroughMS != now.Add(-time.Hour).Truncate(time.Hour).UnixMilli() {
		t.Fatalf("registered %+v at %d", w, now.UnixMilli())
	}
	member = 9
	now = now.Add(time.Minute)
	if err := ops.flushUsage(ctx, false); err != nil {
		t.Fatal(err)
	}
	if writers, _ := st.MeteringWriters(ctx); len(writers) != 1 || writers[0].MemberID != 9 {
		t.Fatalf("writers = %+v, want the member read again", writers)
	}
	if other := newTokenWriter(st); other.id == ops.tokens.id {
		t.Fatal("two writers got the same id")
	}
}

// Stamps increase strictly also when the clock steps back, so a write's
// stamp names it alone.
func TestTokenWritesStampsIncreaseWhenTheClockStepsBack(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 5, 0, 0, time.UTC)
	ops, st, _ := newTestOpsStats(t, &now)
	ctx := context.Background()
	var stamps []int64
	write := ops.tokens.write
	ops.tokens.write = func(ctx context.Context, f store.TokenFlush) (store.TokenFlushResult, error) {
		stamps = append(stamps, f.Stamp)
		return write(ctx, f)
	}
	for _, step := range []time.Duration{0, -time.Hour, time.Second, 0} {
		now = now.Add(step)
		if err := ops.flushUsage(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < len(stamps); i++ {
		if stamps[i] <= stamps[i-1] {
			t.Fatalf("stamps = %v, want them increasing", stamps)
		}
	}
	if writers, _ := st.MeteringWriters(ctx); writers[0].LastFlushMS != stamps[len(stamps)-1] {
		t.Fatalf("row = %+v, want the last stamp %d", writers[0], stamps[len(stamps)-1])
	}
}

// A write that failed before its commit gives its delta back: the next
// write adds it, once, and the status reports the failure and then the
// recovery.
func TestTokenWritesGiveBackAWriteThatRolledBack(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 5, 0, 0, time.UTC)
	ops, st, _ := newTestOpsStats(t, &now)
	ctx := context.Background()
	write := ops.tokens.write
	ops.tokens.write = func(context.Context, store.TokenFlush) (store.TokenFlushResult, error) {
		return store.TokenFlushResult{}, fmt.Errorf("%w: database is locked", store.ErrTokenWriteRolledBack)
	}
	ops.observeRequest(finished(17, 3, now, 100, 0))
	if err := ops.flushUsage(ctx, false); err == nil {
		t.Fatal("a failed write reported success")
	}
	ops.mu.Lock()
	last := ops.last
	ops.mu.Unlock()
	if last.flushErr == "" || last.flushRows != 1 || len(ops.tokens.pending) != 0 {
		t.Fatalf("after a rolled back write: status %+v, pending %d", last, len(ops.tokens.pending))
	}
	ops.tokens.write = write
	now = now.Add(time.Minute)
	if err := ops.flushUsage(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := tokenRequests(t, st); got != 1 {
		t.Fatalf("requests = %d, want the given-back one once", got)
	}
	ops.mu.Lock()
	last = ops.last
	ops.mu.Unlock()
	if last.flushErr != "" || last.flushRows != 1 {
		t.Fatalf("status after the recovery = %+v", last)
	}
}

// A write whose commit was asked for and then failed may have committed
// (dqlite answers so when the leader changes during the commit). Its delta
// is kept pending, never given back: here it did commit, and the next write
// finds that from the writer's row and leaves it out, so nothing counts
// twice. A pending write that did not commit is added by the next one.
func TestTokenWritesDropAWriteThatCommittedDespiteAnError(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 5, 0, 0, time.UTC)
	ops, st, _ := newTestOpsStats(t, &now)
	ctx := context.Background()
	write := ops.tokens.write
	committedAnyway := func(ctx context.Context, f store.TokenFlush) (store.TokenFlushResult, error) {
		if _, err := write(ctx, f); err != nil {
			t.Fatal(err)
		}
		return store.TokenFlushResult{}, errors.New("commit outcome unknown: leader lost")
	}
	notCommitted := func(context.Context, store.TokenFlush) (store.TokenFlushResult, error) {
		return store.TokenFlushResult{}, errors.New("commit outcome unknown: leader lost")
	}

	ops.observeRequest(finished(17, 3, now, 100, 0))
	ops.tokens.write = committedAnyway
	if err := ops.flushUsage(ctx, false); err == nil {
		t.Fatal("the write reported success")
	}
	now = now.Add(time.Minute)
	ops.observeRequest(finished(17, 3, now, 100, 0))
	ops.observeRequest(finished(17, 3, now, 100, 0))
	ops.tokens.write = notCommitted
	if err := ops.flushUsage(ctx, false); err == nil {
		t.Fatal("the write reported success")
	}
	if got := tokenRequests(t, st); got != 1 {
		t.Fatalf("requests = %d before the next write, want the one that committed", got)
	}
	// The status shows both writes of unknown outcome and when the first
	// was made, and clears once a write succeeds.
	ops.mu.Lock()
	unresolved, since := ops.last.unresolvedWrites, ops.last.unresolvedSince
	ops.mu.Unlock()
	if first := now.Add(-time.Minute); unresolved != 2 || !since.Equal(first) {
		t.Fatalf("status = %d writes since %v, want 2 since %v", unresolved, since, first)
	}
	now = now.Add(time.Minute)
	ops.observeRequest(finished(17, 3, now, 100, 0))
	ops.tokens.write = write
	if err := ops.flushUsage(ctx, false); err != nil {
		t.Fatal(err)
	}
	ops.mu.Lock()
	unresolved, since = ops.last.unresolvedWrites, ops.last.unresolvedSince
	ops.mu.Unlock()
	if unresolved != 0 || !since.IsZero() {
		t.Fatalf("status after a write that succeeded = %d since %v, want none", unresolved, since)
	}
	if got := tokenRequests(t, st); got != 4 {
		t.Fatalf("requests = %d, want 1 + 2 + 1 with the committed write counted once", got)
	}
	if len(ops.tokens.pending) != 0 {
		t.Fatalf("pending = %d after a write that committed", len(ops.tokens.pending))
	}
}

// A writer whose row was forgotten while a write of unknown outcome was
// pending cannot tell whether that write committed: here it did, and the
// closer, its clock a day ahead, deleted the row a minute later. The next
// write drops it rather than count it twice, and the log says so.
func TestTokenWritesDropAPendingWriteWhoseRowWasForgotten(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 5, 0, 0, time.UTC)
	ops, st, _ := newTestOpsStats(t, &now)
	var logged bytes.Buffer
	ops.log = slog.New(slog.NewTextHandler(&logged, nil))
	ctx := context.Background()
	write := ops.tokens.write
	if err := ops.flushUsage(ctx, false); err != nil {
		t.Fatal(err)
	}
	ops.observeRequest(finished(17, 3, now, 100, 0))
	ops.tokens.write = func(ctx context.Context, f store.TokenFlush) (store.TokenFlushResult, error) {
		if _, err := write(ctx, f); err != nil {
			t.Fatal(err)
		}
		return store.TokenFlushResult{}, errors.New("commit outcome unknown: leader lost")
	}
	if err := ops.flushUsage(ctx, false); err == nil {
		t.Fatal("the write reported success")
	}
	ahead := now.Add(25 * time.Hour).UnixMilli()
	if _, err := st.FlushTokenUsage(ctx, store.TokenFlush{Writer: "leader", AtMS: ahead, Stamp: ahead}); err != nil {
		t.Fatal(err)
	}
	if out, err := st.CommitMeteringMinute(ctx, store.MeteringMinute{Writer: "leader", NowMS: ahead}); err != nil || out.Forgotten != 1 {
		t.Fatalf("the closer a day ahead = %+v, %v, want this writer's row forgotten", out, err)
	}
	now = now.Add(time.Minute)
	ops.observeRequest(finished(17, 3, now, 100, 0))
	ops.tokens.write = write
	if err := ops.flushUsage(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := tokenRequests(t, st); got != 2 {
		t.Fatalf("requests = %d, want 2: the pending write that committed is not counted again", got)
	}
	if !strings.Contains(logged.String(), "dropped_writes=1") || !strings.Contains(logged.String(), "requests=1") {
		t.Fatalf("log = %q, want the dropped write and its request", logged.String())
	}
	// The drop is counted where it outlives the process, and the status
	// shows it.
	// Nothing is closed, so the drop is recorded on the first period, the
	// anchor.
	if state, err := st.MeteringState(ctx, now.UnixMilli(), 0); err != nil || state.DroppedRows != 1 || state.DroppedLatestRecordedHourMS != state.FirstPeriodMS {
		t.Fatalf("metering state = %+v, %v, want the dropped row recorded on the first period", state, err)
	}
}

// A delta that belongs to a closed metering hour goes to the first open one
// and the status counts it late; the final write marks the writer done.
func TestTokenWritesCountLateRowsAndFinishTheWriter(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 5, 0, 0, time.UTC)
	ops, st, _ := newTestOpsStats(t, &now)
	ctx := context.Background()
	closed := now.UnixMilli()
	if err := st.DB().Exec(`DELETE FROM metering_periods`).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.MeteringPeriod{HourMS: now.Truncate(time.Hour).Add(-time.Hour).UnixMilli()}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.MeteringPeriod{HourMS: now.Truncate(time.Hour).UnixMilli(), ClosedAtMS: &closed}).Error; err != nil {
		t.Fatal(err)
	}
	ops.observeRequest(finished(17, 3, now, 100, 0))
	ops.finalFlush()
	rows := usageRows(t, st)
	if len(rows) != 1 || rows[0].HourMS != now.Truncate(time.Hour).Add(time.Hour).UnixMilli() {
		t.Fatalf("rows = %+v, want the request in 11:00", rows)
	}
	ops.mu.Lock()
	late := ops.last.lateRows
	ops.mu.Unlock()
	if late != 1 {
		t.Fatalf("late rows = %d, want 1", late)
	}
	if writers, _ := st.MeteringWriters(ctx); len(writers) != 1 || writers[0].FlushedThroughMS != store.MeteringWriterDone {
		t.Fatalf("writers = %+v, want this one done", writers)
	}
}

// The writes run on their own ticker until ctx ends; a cancelled loop
// returns without a write of its own (the final one is finalFlush's).
func TestTokenWritesStopWithTheirContext(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 5, 0, 0, time.UTC)
	ops, st, _ := newTestOpsStats(t, &now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		ops.runTokenWrites(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the writes did not stop with their context")
	}
	if writers, _ := st.MeteringWriters(context.Background()); len(writers) != 0 {
		t.Fatalf("writers = %+v, want no write from a cancelled loop", writers)
	}
}
