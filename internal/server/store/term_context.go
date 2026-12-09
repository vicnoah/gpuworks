package store

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"gorm.io/gorm"
)

// WithTermContext is a view of s for the workers of a leadership term
// (ADR 0109 decision 2): the same database and the same state, whose every
// statement also stops waiting for the database when the term ends. term is the context of the calls
// of the term running now, nil between terms, when the view's statements run
// as s's do.
//
// A leader-only worker is built once and runs in many terms, and most store
// methods take no context, or run on one of their own made from
// context.Background(). Without the view, a worker of a term that has ended
// waits for the database as long as the database takes: on a member that
// lost its majority, until a leader is elected, past the term's drain limit
// (GWKS-784). The view binds the term at its connection pools, below every
// method, so the end of the term ends the wait whichever context the method
// used. A statement keeps its own context's end and values as well.
//
// The view shares s's state (storeState): caches, counters and every
// setting a setter installs there reach it at once. What the view copies
// when it is made are s's handles and the fields beside them on Store
// itself, so a call that changes those on s afterwards does not reach the
// view: SetLocalSchedulingLeader is the one setter that can (it gives a
// single-process store a scheduling handle), and it is called before any
// view is made.
func (s *Store) WithTermContext(term func() context.Context) *Store {
	view := *s
	view.schedulingKey = s.schedulingWriter()
	if s.schedulingKey != nil {
		view.schedulingKey = s.schedulingKey
	}
	// A handle s holds twice (the scheduling pool of a single SQLite
	// database is its writer) stays one handle in the view.
	bound := map[*gorm.DB]*gorm.DB{}
	for _, handle := range []**gorm.DB{&view.db, &view.readDB, &view.schedulingDB, &view.readinessDB} {
		if *handle == nil {
			continue
		}
		if b, ok := bound[*handle]; ok {
			*handle = b
			continue
		}
		b := bindTerm(*handle, term)
		bound[*handle] = b
		*handle = b
	}
	return &view
}

// bindTerm is db with its statements run through a termPool.
func bindTerm(db *gorm.DB, term func() context.Context) *gorm.DB {
	ctx := db.Statement.Context
	if ctx == nil {
		ctx = context.Background()
	}
	// A new session with its own statement and configuration, so the pool
	// set below is the view's alone.
	view := db.Session(&gorm.Session{NewDB: true, Context: ctx})
	pool := &termPool{ConnPool: db.Statement.ConnPool, term: term}
	view.Statement.ConnPool = pool
	view.Config.ConnPool = pool
	return view
}

// termPool is a connection pool whose statements and transactions end when
// the running term's calls do, as well as when their own context does.
type termPool struct {
	gorm.ConnPool
	term func() context.Context
}

// termCall is the context one statement or transaction runs on, and what
// releases it once it no longer needs to follow the term.
type termCall struct {
	ctx     context.Context
	release func()
}

// call is the context a statement made on ctx runs on. Between terms it is
// ctx. A ctx that cannot end gives way to the term's, keeping its values. A
// ctx that can end is joined with the term's: the call ends when either
// does, and release drops the join from both, so a long term, or a caller's
// context used for many statements, does not keep an entry for each.
//
// The join ends at once when either has already ended: database/sql looks
// at the context before it waits for a connection, and a call that came
// after its term must not slip through before the term's end is noticed.
//
// The term's end reaches what waits for a connection, the writer's
// admission and the start of a transaction, and rolls back a transaction
// left open. Whether a request already inside the driver is cut is the
// driver's: the patched go-dqlite client the cluster build links ends one
// when its context ends (ADR 0080), the upstream client bounds a request
// by the context's deadline only, and the term has none. A connection
// still looking for the database leader sees the end between its
// attempts, after the client's backoff.
func (p *termPool) call(ctx context.Context) termCall {
	term := p.term()
	nothing := func() {}
	if term == nil {
		return termCall{ctx: ctx, release: nothing}
	}
	if ctx.Done() == nil {
		return termCall{ctx: termValues{Context: term, values: ctx}, release: nothing}
	}
	joined := &joinedContext{values: ctx, term: term, done: make(chan struct{}), holds: 1}
	stopTerm := context.AfterFunc(term, func() { joined.end(term.Err()) })
	stopOwn := context.AfterFunc(ctx, func() { joined.end(ctx.Err()) })
	joined.setUnjoin(func() { stopTerm(); stopOwn() })
	if err := term.Err(); err != nil {
		joined.end(err)
	} else if err := ctx.Err(); err != nil {
		joined.end(err)
	}
	return termCall{ctx: joined, release: joined.drop}
}

func (p *termPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	call := p.call(ctx)
	defer call.release()
	return p.ConnPool.PrepareContext(call.ctx, query)
}

func (p *termPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	call := p.call(ctx)
	defer call.release()
	return p.ConnPool.ExecContext(call.ctx, query, args...)
}

// QueryContext's rows follow the term and the caller's context until they
// are closed: database/sql derives the context it watches the rows on from
// the call's, and that context's hold on the join ends when the rows close
// (joinedContext.AfterFunc). The driver fetches the rest of a result, and
// interrupts an unfinished one, on that context.
func (p *termPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	call := p.call(ctx)
	defer call.release()
	return p.ConnPool.QueryContext(call.ctx, query, args...)
}

func (p *termPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	call := p.call(ctx)
	defer call.release()
	return p.ConnPool.QueryRowContext(call.ctx, query, args...)
}

// BeginTx begins a transaction that follows the term until it commits or
// rolls back.
func (p *termPool) BeginTx(ctx context.Context, options *sql.TxOptions) (gorm.ConnPool, error) {
	call := p.call(ctx)
	var tx gorm.ConnPool
	var err error
	switch beginner := p.ConnPool.(type) {
	case gorm.TxBeginner:
		tx, err = beginner.BeginTx(call.ctx, options)
	case gorm.ConnPoolBeginner:
		tx, err = beginner.BeginTx(call.ctx, options)
	default:
		err = gorm.ErrInvalidTransaction
	}
	if err != nil {
		call.release()
		return nil, err
	}
	committer, ok := tx.(gorm.TxCommitter)
	if !ok {
		call.release()
		return nil, gorm.ErrInvalidTransaction
	}
	return &termTx{ConnPool: tx, tx: committer, ctx: call.ctx, release: sync.OnceFunc(call.release)}, nil
}

// GetDBConn is the database behind the pool, as (*gorm.DB).DB asks for it.
func (p *termPool) GetDBConn() (*sql.DB, error) {
	if connector, ok := p.ConnPool.(gorm.GetDBConnector); ok {
		return connector.GetDBConn()
	}
	if db, ok := p.ConnPool.(*sql.DB); ok {
		return db, nil
	}
	return nil, gorm.ErrInvalidDB
}

// termTx is a transaction of a termPool: it stops following the term once
// it commits or rolls back.
type termTx struct {
	gorm.ConnPool
	tx      gorm.TxCommitter
	ctx     context.Context
	release func()
}

// Commit rolls back instead when the transaction's term has already ended,
// so its end is not left to the goroutine database/sql watches it from.
func (t *termTx) Commit() error {
	defer t.release()
	if err := t.ctx.Err(); err != nil {
		_ = t.tx.Rollback()
		return err
	}
	return t.tx.Commit()
}

func (t *termTx) Rollback() error {
	defer t.release()
	return t.tx.Rollback()
}

// termValues is a term's context with the values of a call's own context,
// which has no end: it ends, and has its deadline, as the term does.
type termValues struct {
	context.Context
	values context.Context
}

func (c termValues) Value(key any) any {
	if v := c.values.Value(key); v != nil {
		return v
	}
	return c.Context.Value(key)
}

// joinedContext is a call's own context, ended early when the term ends. Its
// deadline is the call's own: the term has none.
//
// It stays joined to both while anything holds it: the call until it
// returns, and every context derived from it (database/sql's rows and
// transaction watchers, the driver's own) until that one is canceled or
// stopped. Once nothing holds it, unjoin drops its entries on the term's and
// the caller's contexts, so a long term, or a caller's context used for many
// statements, keeps none for a statement that is over.
type joinedContext struct {
	values context.Context
	term   context.Context
	done   chan struct{}
	once   sync.Once

	mu    sync.Mutex
	err   error
	holds int
	after map[*func()]struct{}
	// unjoin drops c's entries on the term's and the caller's contexts; nil
	// once done.
	unjoin func()
}

// setUnjoin records how c leaves its two contexts, or leaves them at once
// when c already ended (the term's or the caller's end may run before the
// call has registered both).
func (c *joinedContext) setUnjoin(unjoin func()) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		unjoin()
		return
	}
	c.unjoin = unjoin
	c.mu.Unlock()
}

// takeUnjoin is unjoin, once. Called under c.mu.
func (c *joinedContext) takeUnjoin() func() {
	u := c.unjoin
	c.unjoin = nil
	if u == nil {
		return func() {}
	}
	return u
}

// AfterFunc is what context.WithCancel and context.AfterFunc register a
// context derived from c through: f runs, on its own goroutine, when c ends,
// and the derived context holds c joined until stop is called, which it does
// when it is canceled.
func (c *joinedContext) AfterFunc(f func()) (stop func() bool) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		go f()
		return func() bool { return false }
	}
	key := &f
	if c.after == nil {
		c.after = map[*func()]struct{}{}
	}
	c.after[key] = struct{}{}
	c.holds++
	c.mu.Unlock()
	return func() bool {
		c.mu.Lock()
		_, ok := c.after[key]
		delete(c.after, key)
		c.mu.Unlock()
		if ok {
			c.drop()
		}
		return ok
	}
}

// drop ends one hold; the last one unjoins c.
func (c *joinedContext) drop() {
	c.mu.Lock()
	c.holds--
	unjoin := func() {}
	if c.holds == 0 {
		unjoin = c.takeUnjoin()
	}
	c.mu.Unlock()
	unjoin()
}

func (c *joinedContext) end(err error) {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = err
		after := c.after
		c.after = nil
		// What derived contexts hold is over: they are canceled below
		// without stopping their entries.
		unjoin := c.takeUnjoin()
		c.mu.Unlock()
		close(c.done)
		for f := range after {
			go (*f)()
		}
		unjoin()
	})
}

func (c *joinedContext) Deadline() (time.Time, bool) { return c.values.Deadline() }
func (c *joinedContext) Done() <-chan struct{}       { return c.done }
func (c *joinedContext) Value(key any) any {
	if v := c.values.Value(key); v != nil {
		return v
	}
	return c.term.Value(key)
}

func (c *joinedContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
