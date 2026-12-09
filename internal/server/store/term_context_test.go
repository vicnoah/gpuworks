package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/bus"
)

// termSlot is what a test's term view reads as the running term.
type termSlot struct {
	ctx atomic.Pointer[context.Context]
}

func (t *termSlot) begin() context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	t.ctx.Store(&ctx)
	return cancel
}

func (t *termSlot) end() { t.ctx.Store(nil) }

func (t *termSlot) current() context.Context {
	if ctx := t.ctx.Load(); ctx != nil {
		return *ctx
	}
	return nil
}

// holdEveryConnection takes every connection of db's pool, as a member that
// lost its majority has no connection to give: every statement on that pool
// then waits for one. The returned function gives them back.
func holdEveryConnection(t *testing.T, db *gorm.DB) func() {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	var held []*sql.Conn
	for range pool.Stats().MaxOpenConnections {
		conn, err := pool.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	var once atomic.Bool
	release := func() {
		if once.CompareAndSwap(false, true) {
			for _, conn := range held {
				_ = conn.Close()
			}
		}
	}
	t.Cleanup(release)
	return release
}

// waitForAWaiter returns once a statement waits for one of pool's
// connections.
func waitForAWaiter(t *testing.T, pool *sql.DB, before int64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for pool.Stats().WaitCount <= before {
		if time.Now().After(deadline) {
			t.Fatal("no statement waited for a connection")
		}
		time.Sleep(time.Millisecond)
	}
}

// A call made through a term view without a context waits for the database
// only as long as the term runs: on a member whose database has no
// connection to give (one that lost its majority), the end of the term ends
// the wait, for a read, a statement on the read pool and a transaction
// alike. The same call on the store itself waits until the
// database answers (GWKS-784).
func TestATermViewsCallEndsWithItsTerm(t *testing.T) {
	for _, tc := range []struct {
		name string
		// pool is the handle the call waits on.
		pool func(*Store) *gorm.DB
		call func(*Store) error
	}{
		{"read", func(s *Store) *gorm.DB { return s.db }, func(s *Store) error { _, err := s.InstancesWakeWaiting(); return err }},
		{"read pool", func(s *Store) *gorm.DB { return s.reader() }, func(s *Store) error { _, err := s.ListDeployments(); return err }},
		{"transaction", func(s *Store) *gorm.DB { return s.db }, func(s *Store) error { _, err := s.UsageRollupState(time.Now()); return err }},
		// A caller's context that can end, and has not.
		{"caller's context", func(s *Store) *gorm.DB { return s.db }, func(s *Store) error {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := s.SchedulingGeneration(ctx)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A database file, so the read pool is a pool of its own.
			s, err := Open(filepath.Join(t.TempDir(), "gpuworks.db"), bus.New())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			if tc.name == "read pool" && s.readDB == nil {
				t.Fatal("a store on a database file has no read pool")
			}
			var term termSlot
			view := s.WithTermContext(term.current)
			endTerm := term.begin()
			defer endTerm()
			handle := tc.pool(s)
			pool, err := handle.DB()
			if err != nil {
				t.Fatal(err)
			}
			release := holdEveryConnection(t, handle)

			before := pool.Stats().WaitCount
			onStore := make(chan error, 1)
			go func() { onStore <- tc.call(s) }()
			waitForAWaiter(t, pool, before)
			before = pool.Stats().WaitCount
			onView := make(chan error, 1)
			go func() { onView <- tc.call(view) }()
			waitForAWaiter(t, pool, before)

			endTerm()
			select {
			case err := <-onView:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("the view's call ended with %v; want the term's end", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the view's call still waits for the database after its term ended")
			}
			select {
			case err := <-onStore:
				t.Fatalf("the store's own call returned (%v) while the database had no connection", err)
			default:
			}
			release()
			if err := <-onStore; err != nil {
				t.Fatalf("the store's own call, once the database answered: %v", err)
			}
		})
	}
}

// Between terms a view's call runs as the store's does. Once the term ended
// (its workers still returning) a view's call fails at once, whatever its
// context, while the store's own calls go on; a call's own end still counts
// during the term.
func TestATermViewOutsideItsTermIsTheStore(t *testing.T) {
	s := newTestStore(t)
	var term termSlot
	view := s.WithTermContext(term.current)
	if _, err := view.InstancesWakeWaiting(); err != nil {
		t.Fatalf("a call between terms: %v", err)
	}
	endTerm := term.begin()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := view.SchedulingGeneration(ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("a call on an ended context of its own during the term: %v; want its end", err)
	}
	endTerm() // the term ended; its workers are still returning
	if _, err := view.InstancesWakeWaiting(); !errors.Is(err, context.Canceled) {
		t.Fatalf("a call without a context after the term ended: %v; want the term's end", err)
	}
	if _, err := view.SchedulingGeneration(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("a call with a context of its own after the term ended: %v; want the term's end", err)
	}
	// A write on a context that can end, after the term ended, does not land
	// (the term's end is noticed before the statement runs, every time).
	own, stopOwn := context.WithCancel(context.Background())
	defer stopOwn()
	for i := range 200 {
		if _, err := view.SchedulingGeneration(own); !errors.Is(err, context.Canceled) {
			t.Fatalf("call %d on a live context of its own after the term ended: %v; want the term's end", i, err)
		}
	}
	if _, err := s.InstancesWakeWaiting(); err != nil {
		t.Fatalf("the store's own call after the view's term ended: %v", err)
	}
	term.end()
	if _, err := view.InstancesWakeWaiting(); err != nil {
		t.Fatalf("a call once no term runs: %v", err)
	}
}

// A view is the store, not a copy of it: what one writes the other reads,
// a write through the view is published on the store's bus, and a term
// worker's write after its term ended does not land.
func TestATermViewSharesTheStore(t *testing.T) {
	s := newTestStore(t)
	var term termSlot
	view := s.WithTermContext(term.current)
	endTerm := term.begin()
	defer endTerm()
	sub := s.Bus.Subscribe(4, "deployment")
	defer sub.Close()
	dep, err := view.CreateDeployment(&Deployment{Name: "v", ServedName: "v", State: DeployActive, Sleepable: true})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-sub.C():
	case <-time.After(5 * time.Second):
		t.Fatal("a write through the view was not published on the store's bus")
	}
	if got, err := s.GetDeployment(dep.ID); err != nil || got.Name != "v" {
		t.Fatalf("the store read %+v (%v) after the view wrote it", got, err)
	}
	if _, err := s.CreateInstance(&Instance{UUID: "v-1", DeploymentID: dep.ID, State: "running", SleepLevel: 1, DesiredStateJSON: `{"uuid":"v-1","desired_sleep":1}`}); err != nil {
		t.Fatal(err)
	}

	endTerm()
	if err := view.MarkWakeWaiting(dep.ID, []string{"v-1"}, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("a write after the term ended: %v; want the term's end", err)
	}
	if waiting, err := s.InstancesWakeWaiting(); err != nil || len(waiting) != 0 {
		t.Fatalf("after the refused write the store holds %+v (%v)", waiting, err)
	}
}

// A view's scheduling write is fenced by the store's scheduling generation:
// once the store notes the loss of its leadership, a decision the view
// commits is refused, as the store's own is.
func TestATermViewsSchedulingWriteIsFencedByTheLoss(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	var term termSlot
	view := s.WithTermContext(term.current)
	endTerm := term.begin()
	defer endTerm()
	if err := s.BeginSchedulingLeadership(ctx); err != nil {
		t.Fatal(err)
	}
	decide := func(st *Store) error { return st.WithSchedulingTx(ctx, func(*SchedulingTx) error { return nil }) }
	if err := decide(view); err != nil {
		t.Fatalf("a decision while this member leads: %v", err)
	}
	if err := s.NoteSchedulingLeadership(ctx, false); err != nil {
		t.Fatal(err)
	}
	for name, st := range map[string]*Store{"view": view, "store": s} {
		if err := decide(st); !errors.Is(err, ErrStaleSchedulingGeneration) {
			t.Errorf("the %s's decision after the loss: %v; want %v", name, err, ErrStaleSchedulingGeneration)
		}
	}
	// A view made after the loss is fenced too.
	if err := decide(s.WithTermContext(term.current)); !errors.Is(err, ErrStaleSchedulingGeneration) {
		t.Errorf("a later view's decision after the loss: %v; want %v", err, ErrStaleSchedulingGeneration)
	}
}

// A caller's context used for many statements through a view keeps no entry
// for any of them once each has returned: a worker passes its term's
// context to every call for weeks.
func TestATermViewLeavesNothingOnTheCallersContext(t *testing.T) {
	s := newTestStore(t)
	var term termSlot
	view := s.WithTermContext(term.current)
	endTerm := term.begin()
	defer endTerm()
	caller := &countingContext{Context: context.Background(), done: make(chan struct{})}
	for range 100 {
		if _, err := view.SchedulingGeneration(caller); err != nil {
			t.Fatal(err)
		}
		// A query whose rows are read after the statement returned.
		var rows []Instance
		if err := view.reader().WithContext(caller).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		// A write in a transaction.
		if err := view.db.WithContext(caller).Transaction(func(tx *gorm.DB) error {
			return tx.Save(&Setting{Key: "term.view.test", Value: "1"}).Error
		}); err != nil {
			t.Fatal(err)
		}
	}
	if n := caller.live.Load(); n != 0 {
		t.Fatalf("%d entries left on the caller's context after its statements returned", n)
	}
}

// countingContext is a context that can end and counts the AfterFunc
// entries registered on it and not yet stopped.
type countingContext struct {
	context.Context
	done chan struct{}
	live atomic.Int64
}

func (c *countingContext) Done() <-chan struct{} { return c.done }
func (c *countingContext) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

func (c *countingContext) AfterFunc(f func()) func() bool {
	c.live.Add(1)
	var stopped atomic.Bool
	return func() bool {
		if stopped.CompareAndSwap(false, true) {
			c.live.Add(-1)
			return true
		}
		return false
	}
}

// openTermRows opens, through a term view, rows of a result larger than one
// fetch and reads the first, as a worker reading a large list does; the rest
// is fetched on the rows' context.
func openTermRows(t *testing.T, s *Store, view *Store, caller context.Context) *sql.Rows {
	t.Helper()
	settings := make([]Setting, 300)
	for i := range settings {
		settings[i] = Setting{Key: fmt.Sprintf("term.rows.%03d", i), Value: "1"}
	}
	if err := s.db.Create(&settings).Error; err != nil {
		t.Fatal(err)
	}
	rows, err := view.reader().WithContext(caller).Model(&Setting{}).Where("key LIKE ?", "term.rows.%").Rows()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rows.Close() })
	if !rows.Next() {
		t.Fatalf("no first row: %v", rows.Err())
	}
	return rows
}

// waitRowsEnded returns once rows ended with want, and fails t otherwise.
func waitRowsEnded(t *testing.T, rows *sql.Rows, want error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for rows.Err() == nil {
		if time.Now().After(deadline) {
			t.Fatal("the rows were still open after their context ended")
		}
		time.Sleep(time.Millisecond)
	}
	if err := rows.Err(); !errors.Is(err, want) {
		t.Fatalf("the rows ended with %v, want %v", err, want)
	}
	if rows.Next() {
		t.Fatal("the rows gave another row after they ended")
	}
}

// A query's rows, read after the query returned, end when the caller's
// context does, as they do on the store itself: the driver fetches the rest
// of the result on the rows' context (ADR 0109 decision 2).
//
//	go test ./internal/server/store -count=1 -run '^TestATermViewsRowsEndWithTheCallersContext$'
func TestATermViewsRowsEndWithTheCallersContext(t *testing.T) {
	s := newTestStore(t)
	var term termSlot
	view := s.WithTermContext(term.current)
	endTerm := term.begin()
	defer endTerm()
	caller, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows := openTermRows(t, s, view, caller)
	cancel()
	waitRowsEnded(t, rows, context.Canceled)
}

// A query's rows end when the term does, whatever the caller's context: a
// worker of a term that has ended does not read on past the drain limit.
//
//	go test ./internal/server/store -count=1 -run '^TestATermViewsRowsEndWithTheTerm$'
func TestATermViewsRowsEndWithTheTerm(t *testing.T) {
	s := newTestStore(t)
	var term termSlot
	view := s.WithTermContext(term.current)
	endTerm := term.begin()
	caller, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows := openTermRows(t, s, view, caller)
	endTerm()
	waitRowsEnded(t, rows, context.Canceled)
}

// Open rows keep their entries on the caller's and the term's contexts, and
// closing them drops both.
//
//	go test ./internal/server/store -count=1 -run '^TestATermViewsRowsLeaveNothingOnceClosed$'
func TestATermViewsRowsLeaveNothingOnceClosed(t *testing.T) {
	s := newTestStore(t)
	termCtx := &countingContext{Context: context.Background(), done: make(chan struct{})}
	var term termSlot
	var ctx context.Context = termCtx
	term.ctx.Store(&ctx)
	view := s.WithTermContext(term.current)
	caller := &countingContext{Context: context.Background(), done: make(chan struct{})}
	rows := openTermRows(t, s, view, caller)
	if c, tm := caller.live.Load(), termCtx.live.Load(); c != 1 || tm != 1 {
		t.Fatalf("open rows hold %d entries on the caller's context and %d on the term's, want 1 and 1", c, tm)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if c, tm := caller.live.Load(), termCtx.live.Load(); c != 0 || tm != 0 {
		t.Fatalf("closed rows left %d entries on the caller's context and %d on the term's", c, tm)
	}
}
