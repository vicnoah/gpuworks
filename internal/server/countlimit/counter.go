package countlimit

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Reader reads what every tenant holds now, by tenant: one read of the live
// instances (with the cards of their nodes) and one count of the
// deployments, for the whole installation. Counter calls it off the hot
// path, at most once per floor.
type Reader func(ctx context.Context) (map[uint]Usage, error)

// Config builds a Counter.
type Config struct {
	// Limits are the limits in force, pushed state's (one atomic load);
	// nil limits nothing.
	Limits func() *Limits
	// Read reads the usage.
	Read Reader
	// Changed is a number that moves whenever a row Read counts may have
	// changed: the bus generations of the instance and deployment topics.
	// The events are hints, merged and possibly dropped, so a change is
	// never counted from an event: it makes the counter read again.
	Changed func() uint64
	// Floor is the least time between two reads; zero is one second.
	Floor time.Duration
	// MaxAge is the longest a snapshot is used while a limit is in force,
	// whether or not Changed moved; zero is DefaultMaxAge. Changed is this
	// process's bus, which does not carry the writes of the other members
	// of a control-plane cluster: the age bounds how long a member judges
	// on usage that missed them.
	MaxAge time.Duration
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	Log *slog.Logger
}

// DefaultFloor is the least time between two reads of the usage.
const DefaultFloor = time.Second

// DefaultMaxAge is the longest a snapshot is used without a read.
const DefaultMaxAge = time.Minute

// snapshot is the usage one read found; never modified after it is
// published.
type snapshot struct {
	byTenant map[uint]*Usage
	// changed is Config.Changed as the read began.
	changed uint64
	// readAt is the clock as the read began.
	readAt time.Time
}

// hold is a launch the counter let through: its ask counts as pending use
// of its tenant until a read that began after the launch's rows were
// committed publishes, or until the launch is released unwritten.
type hold struct {
	id        uint64
	tenant    uint
	ask       Ask
	committed bool
	// commitAt is the commit clock when the launch's rows were written.
	commitAt uint64
}

// Counter counts what each tenant holds and answers the limits against it
// (ADR 0102 decision 2). The usage is derived, never stored: it is read
// whole by Run, at most once per floor and only while a limit is in force,
// and published as an immutable snapshot. Between two reads the launches it
// lets through count as pending, so two launches in one pass never both
// take the last of a limit.
type Counter struct {
	cfg   Config
	log   *slog.Logger
	usage atomic.Pointer[snapshot]
	wake  chan struct{}

	// mu guards the pending use; a check that counts it (Admit, Check,
	// View) loads the snapshot under it, so a read that drops holds and
	// publishes their rows does both at once for every check.
	mu      sync.Mutex
	pending map[uint]*Usage
	holds   []hold
	nextID  uint64
	commits uint64
}

// New is a counter over cfg; it reads nothing until Rebuild or Run.
func New(cfg Config) *Counter {
	if cfg.Floor <= 0 {
		cfg.Floor = DefaultFloor
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Changed == nil {
		cfg.Changed = func() uint64 { return 0 }
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = DefaultMaxAge
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Counter{cfg: cfg, log: cfg.Log, wake: make(chan struct{}, 1), pending: map[uint]*Usage{}}
}

// none is the usage of a tenant that holds nothing; never modified.
var none Usage

// Reservation is a launch Admit let through, which the launch commits once
// its rows are written or releases when they are not. The zero value holds
// nothing.
type Reservation struct{ id uint64 }

// Admit answers a launch of tenant asking a: refused with the limit it
// would exceed, or let through and counted as pending until Commit and the
// next read, or Release. ready is false while a limit of tenant is in
// force and the usage has not been read yet: the launch waits rather than
// be judged on nothing. A tenant without a limit a launch counts against
// (LaunchLimited) costs one atomic load and a map lookup; a launch let through allocates nothing once the counter
// has seen its tenant. The counter keeps a, so the caller does not modify
// a.Models afterwards.
func (c *Counter) Admit(tenant uint, a Ask) (r Reservation, refused *Refusal, ready bool) {
	return c.admit(tenant, a, nil)
}

// AdmitReplacing is Admit for a launch that takes over from instances on
// their way out (a drain's replacement, ADR 0102 decision 3.2), credit
// being what those instances hold. Each limit judges what the launch holds
// beyond them (a.Less(credit)) while the tenant is within that limit, and
// the launch in full in a limit the tenant is already past (a lowered
// limit, or a replacement already let through and not yet traded for the
// instance it replaces), so a credit never carries a tenant further past a
// limit, and a limit the tenant is past does not take the credit from the
// others. Either way it counts as pending in full: until a read sees its
// rows, the instance it replaces and it are both counted.
func (c *Counter) AdmitReplacing(tenant uint, a, credit Ask) (r Reservation, refused *Refusal, ready bool) {
	return c.admit(tenant, a, &credit)
}

func (c *Counter) admit(tenant uint, a Ask, credit *Ask) (r Reservation, refused *Refusal, ready bool) {
	t := c.cfg.Limits().tenant(tenant)
	if t == nil || !t.launches() {
		return Reservation{}, nil, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := c.usage.Load()
	if snap == nil {
		return Reservation{}, nil, false
	}
	used, pending := snap.of(tenant), c.pendingOf(tenant)
	judged := &a
	if credit != nil {
		less := t.credited(used, pending, a, *credit)
		judged = &less
	}
	if refused := t.refuse(used, pending, judged); refused != nil {
		return Reservation{}, refused, true
	}
	p := c.pending[tenant]
	if p == nil {
		p = &Usage{}
		c.pending[tenant] = p
	}
	p.add(&a, 1)
	c.nextID++
	c.holds = append(c.holds, hold{id: c.nextID, tenant: tenant, ask: a})
	return Reservation{id: c.nextID}, nil, true
}

// Commit records that r's rows are written: the first read that begins
// after it counts them, and r stops counting as pending then. A read that
// began between the write and Commit counts the rows and keeps r too:
// the launch counts twice until the next read, at most a floor later,
// which only ever refuses more, never lets a limit be passed.
func (c *Counter) Commit(r Reservation) {
	if r.id == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.commits++
	for i := range c.holds {
		if c.holds[i].id == r.id {
			c.holds[i].committed, c.holds[i].commitAt = true, c.commits
			return
		}
	}
}

// Release gives up r unwritten: what it asked stops counting at once.
func (c *Counter) Release(r Reservation) {
	if r.id == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.holds {
		if c.holds[i].id == r.id {
			c.dropLocked(i)
			return
		}
	}
}

// dropLocked removes hold i and its pending use.
func (c *Counter) dropLocked(i int) {
	h := c.holds[i]
	if p := c.pending[h.tenant]; p != nil {
		p.add(&h.ask, -1)
	}
	last := len(c.holds) - 1
	c.holds[i] = c.holds[last]
	c.holds[last] = hold{}
	c.holds = c.holds[:last]
}

// Check answers a write's least estimate a for tenant without reserving
// anything (ADR 0102 decision 3, the intent): the limit it would exceed
// given the last read and the launches let through since, or nil. Before
// the first read it refuses nothing: the launch, and the store's count of
// deployments, still decide.
func (c *Counter) Check(tenant uint, a Ask) *Refusal {
	t := c.cfg.Limits().tenant(tenant)
	if t == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := c.usage.Load()
	if snap == nil {
		return nil
	}
	return t.refuse(snap.of(tenant), c.pendingOf(tenant), &a)
}

// Limited reports whether tenant has a limit in force: one atomic load and
// a map lookup. A caller with nothing to ask of an unlimited tenant skips
// building its ask.
func (c *Counter) Limited(tenant uint) bool { return c.cfg.Limits().tenant(tenant) != nil }

// LaunchLimited reports whether tenant has a limit a launch counts against
// (cards, a GPU model's cards or GPU memory): one atomic load and a map
// lookup. A tenant limited only on deployments launches without waiting
// for the usage to be read.
func (c *Counter) LaunchLimited(tenant uint) bool {
	t := c.cfg.Limits().tenant(tenant)
	return t != nil && t.launches()
}

// DeploymentsCap is tenant's limit on deployments, which the store counts
// again in the transaction that inserts one.
func (c *Counter) DeploymentsCap(tenant uint) (Limit, bool) {
	return c.cfg.Limits().DeploymentsCap(tenant)
}

func (s *snapshot) of(tenant uint) *Usage {
	if u := s.byTenant[tenant]; u != nil {
		return u
	}
	return &none
}

func (c *Counter) pendingOf(tenant uint) *Usage {
	if p := c.pending[tenant]; p != nil {
		return p
	}
	return &none
}

// Ready reports whether the usage has been read since a limit came into
// force, or no limit is in force.
func (c *Counter) Ready() bool { return c.cfg.Limits() == nil || c.usage.Load() != nil }

// Rebuild reads the usage and publishes it, when a limit is in force;
// otherwise it forgets the last read, so a limit pushed later is judged
// on a fresh one. The holds committed before the read began are dropped
// when it publishes: their rows are in it.
func (c *Counter) Rebuild(ctx context.Context) error {
	if c.cfg.Limits() == nil {
		c.mu.Lock()
		c.dropCommittedLocked(c.commits)
		c.usage.Store(nil)
		c.mu.Unlock()
		return nil
	}
	c.mu.Lock()
	mark := c.commits
	c.mu.Unlock()
	changed, readAt := c.cfg.Changed(), c.cfg.Now()
	read, err := c.cfg.Read(ctx)
	if err != nil {
		return err
	}
	snap := &snapshot{byTenant: make(map[uint]*Usage, len(read)), changed: changed, readAt: readAt}
	for tenant, u := range read {
		u := u
		snap.byTenant[tenant] = &u
	}
	c.mu.Lock()
	c.dropCommittedLocked(mark)
	c.usage.Store(snap)
	c.mu.Unlock()
	return nil
}

// dropCommittedLocked drops the holds committed at or before mark.
func (c *Counter) dropCommittedLocked(mark uint64) {
	for i := len(c.holds) - 1; i >= 0; i-- {
		if h := c.holds[i]; h.committed && h.commitAt <= mark {
			c.dropLocked(i)
		}
	}
}

// stale reports whether a read is due: a limit is in force and nothing was
// read yet, a row the read counts may have changed since, the last read is
// MaxAge old, or a committed launch waits for a read to count it; or no
// limit is in force and the last read is still published.
func (c *Counter) stale() bool {
	snap := c.usage.Load()
	if c.cfg.Limits() == nil {
		return snap != nil
	}
	if snap == nil || snap.changed != c.cfg.Changed() || c.cfg.Now().Sub(snap.readAt) >= c.cfg.MaxAge {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, h := range c.holds {
		if h.committed {
			return true
		}
	}
	return false
}

// Request asks Run for a read at its next chance, within the floor.
func (c *Counter) Request() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run reads the usage whenever it is stale, at most once per floor, until
// ctx ends. A failed read keeps the last snapshot and is tried again at
// the next floor.
func (c *Counter) Run(ctx context.Context) {
	tick := time.NewTicker(c.cfg.Floor)
	defer tick.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-c.wake:
			if time.Since(last) < c.cfg.Floor {
				continue // the next tick reads
			}
		}
		if !c.stale() {
			continue
		}
		last = time.Now()
		if err := c.Rebuild(ctx); err != nil && ctx.Err() == nil {
			c.log.Warn("read the usage the count limits are judged on", "err", err)
		}
	}
}
