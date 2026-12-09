package countlimit

import (
	"context"
	"errors"
	"math/rand/v2"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// fakeStore is what Read finds: usage by tenant that a test changes, a
// change counter it moves, and a failure it injects.
type fakeStore struct {
	mu      sync.Mutex
	usage   map[uint]Usage
	fail    error
	reads   atomic.Int64
	changed atomic.Uint64
}

func (f *fakeStore) read(context.Context) (map[uint]Usage, error) {
	f.reads.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	out := make(map[uint]Usage, len(f.usage))
	for k, v := range f.usage {
		out[k] = v
	}
	return out, nil
}

func (f *fakeStore) set(tenant uint, u Usage) {
	f.mu.Lock()
	f.usage[tenant] = u
	f.mu.Unlock()
	f.changed.Add(1)
}

func limitsOf(rows ...Limit) *atomic.Pointer[Limits] {
	p := &atomic.Pointer[Limits]{}
	p.Store(NewLimits(rows))
	return p
}

func newCounter(store *fakeStore, limits *atomic.Pointer[Limits]) *Counter {
	return New(Config{Limits: limits.Load, Read: store.read, Changed: store.changed.Load, Floor: 20 * time.Millisecond})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Every dimension has one name on the wire and back; others are none.
//
//	go test -tags tenantguard -run 'TestDimension|TestLimits|TestCounter|TestAChecked|TestTheHotPath|TestAReadIs|TestRun' ./internal/server/countlimit/
func TestDimensionNames(t *testing.T) {
	for _, d := range []Dimension{Cards, GPUMemoryMiB, Deployments} {
		if got, ok := ParseDimension(d.String()); !ok || got != d {
			t.Errorf("%v: parse(%q) = %v %v", d, d.String(), got, ok)
		}
	}
	for _, s := range []string{"", "replicas", "api_keys", "Cards", "gpu_memory"} {
		if _, ok := ParseDimension(s); ok {
			t.Errorf("%q parsed", s)
		}
	}
	if !Cards.TakesGPUModel() || GPUMemoryMiB.TakesGPUModel() || Deployments.TakesGPUModel() {
		t.Fatal("only cards take a GPU model")
	}
}

// Each limit compares the tenant's use plus what is asked of its own
// dimension with its max: a model's row only the cards of that model,
// memory in whole MiB rounded up, and a dimension asked none of is never
// refused, even at a limit of 0. Another tenant's use is never counted.
func TestLimitsRefuseWhatWouldPassThem(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{
		2: {Cards: 6, CardsByModel: map[string]int64{"A100": 3}, MemoryBytes: 10*mib - 1, Deployments: 2},
		3: {Cards: 100, MemoryBytes: 1 << 40, Deployments: 100},
	}}
	notice := &Notice{Code: "ACME_SHARE", Params: map[string]any{"branch": "east"}}
	c := newCounter(store, limitsOf(
		Limit{Tenant: 2, Dimension: Cards, Max: 8},
		Limit{Tenant: 2, Dimension: Cards, GPUModel: "A100", Max: 4, Notice: notice},
		Limit{Tenant: 2, Dimension: GPUMemoryMiB, Max: 12},
		Limit{Tenant: 2, Dimension: Deployments, Max: 2},
		Limit{Tenant: 4, Dimension: Cards, Max: 0},
	))
	must(t, c.Rebuild(context.Background()))
	for _, tc := range []struct {
		name   string
		tenant uint
		ask    Ask
		want   *Refusal
	}{
		{"two more cards fit", 2, Ask{Cards: 2}, nil},
		{"three do not", 2, Ask{Cards: 3}, &Refusal{Limit: Limit{Tenant: 2, Dimension: Cards, Max: 8}, Used: 6, Asked: 3}},
		{"one more A100 fits", 2, Ask{Cards: 1, Models: []ModelCards{{"A100", 1}}}, nil},
		{"two do not", 2, Ask{Cards: 2, Models: []ModelCards{{"A100", 2}}}, &Refusal{Limit: Limit{Tenant: 2, Dimension: Cards, GPUModel: "A100", Max: 4, Notice: notice}, Used: 3, Asked: 2}},
		{"cards of another model are not the A100's", 2, Ask{Cards: 2, Models: []ModelCards{{"H100", 2}}}, nil},
		{"memory rounds up to whole MiB", 2, Ask{MemoryBytes: 2 * mib}, nil},
		{"one byte past a MiB is another MiB", 2, Ask{MemoryBytes: 2*mib + 1}, &Refusal{Limit: Limit{Tenant: 2, Dimension: GPUMemoryMiB, Max: 12}, Used: 10, Asked: 3}},
		{"a deployment past the limit", 2, Ask{Deployments: 1}, &Refusal{Limit: Limit{Tenant: 2, Dimension: Deployments, Max: 2}, Used: 2, Asked: 1}},
		{"asking none of a full dimension", 2, Ask{Cards: 1}, nil},
		{"a tenant without limits", 3, Ask{Cards: 1000, Deployments: 1000}, nil},
		{"a limit of 0 refuses any card", 4, Ask{Cards: 1}, &Refusal{Limit: Limit{Tenant: 4, Dimension: Cards}, Used: 0, Asked: 1}},
		{"but nothing asked of it", 4, Ask{Deployments: 5}, nil},
	} {
		got := c.Check(tc.tenant, tc.ask)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// A refusal of a write is LIMIT_EXCEEDED with its figures and the owner's
// notice; a launch records the same figures without the notice.
func TestARefusalCarriesItsFigures(t *testing.T) {
	r := &Refusal{Limit: Limit{Tenant: 2, Dimension: Cards, GPUModel: "A100", Max: 4, Notice: &Notice{Code: "ACME_SHARE", Params: map[string]any{"branch": "east"}}}, Used: 3, Asked: 2}
	pe := r.ProductError()
	var got *messages.ProductError
	if !errors.As(pe, &got) || got.Code() != messages.ErrorLimitExceeded {
		t.Fatalf("product error = %v", pe)
	}
	want := map[string]any{"dimension": "cards", "gpu_model": "A100", "level": "tenant", "limit": int64(4), "used": int64(3), "asked": int64(2),
		"notice": map[string]any{"code": "ACME_SHARE", "params": map[string]any{"branch": "east"}}}
	if !reflect.DeepEqual(got.Params(), want) {
		t.Fatalf("params = %#v, want %#v", got.Params(), want)
	}
	plain := &Refusal{Limit: Limit{Tenant: 1, Dimension: Deployments, Max: 0}, Used: 0, Asked: 1}
	if want := map[string]any{"dimension": "deployments", "level": "tenant", "limit": int64(0), "used": int64(0), "asked": int64(1)}; !reflect.DeepEqual(plain.ReasonParams(), want) || !reflect.DeepEqual(plain.ProductError().Params(), want) {
		t.Fatalf("plain = %#v / %#v", plain.ReasonParams(), plain.ProductError().Params())
	}
}

// Launches let through between two reads count as pending: two in one
// pass never both take the last card; a released one gives it back at
// once; a committed one stops counting as pending only when a read that
// began after its commit publishes.
func TestCounterCountsWhatItLetsThroughUntilARead(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{2: {Cards: 2}}}
	c := newCounter(store, limitsOf(Limit{Tenant: 2, Dimension: Cards, Max: 4}))
	if _, _, ready := c.Admit(2, Ask{Cards: 1}); ready {
		t.Fatal("a launch was judged before the usage was read")
	}
	if c.Check(2, Ask{Cards: 10}) != nil {
		t.Fatal("an intent was refused before the usage was read")
	}
	must(t, c.Rebuild(context.Background()))
	first, refused, ready := c.Admit(2, Ask{Cards: 2})
	if !ready || refused != nil {
		t.Fatalf("first = %v %v", refused, ready)
	}
	if _, refused, _ := c.Admit(2, Ask{Cards: 1}); refused == nil || refused.Used != 4 {
		t.Fatalf("the second launch of the pass = %+v, want refused with 4 used", refused)
	}
	c.Release(first)
	again, refused, _ := c.Admit(2, Ask{Cards: 2})
	if refused != nil {
		t.Fatalf("after the release = %+v", refused)
	}
	// The launch's rows are written; a read that began before the commit
	// does not drop it.
	mark := c.commits
	c.Commit(again)
	store.set(2, Usage{Cards: 4})
	c.mu.Lock()
	c.dropCommittedLocked(mark)
	c.mu.Unlock()
	if p := c.pendingOf(2); p.Cards != 2 {
		t.Fatalf("pending after a read from before the commit = %d, want 2", p.Cards)
	}
	if !c.stale() {
		t.Fatal("a committed launch does not make the usage stale")
	}
	must(t, c.Rebuild(context.Background()))
	if p := c.pendingOf(2); p.Cards != 0 || len(c.holds) != 0 {
		t.Fatalf("pending after the read = %+v, holds %d", p, len(c.holds))
	}
	if _, refused, _ := c.Admit(2, Ask{Cards: 1}); refused == nil || refused.Used != 4 {
		t.Fatalf("after the read = %+v, want refused with 4 used", refused)
	}
	if c.stale() {
		t.Fatal("stale with nothing changed")
	}
}

// Lowering a limit below what a tenant holds only refuses new work: the
// counter neither forgets what runs nor asks anything to stop, and raising
// it lets new work through again.
func TestALoweredLimitOnlyRefusesNewWork(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{2: {Cards: 3}}}
	limits := limitsOf(Limit{Tenant: 2, Dimension: Cards, Max: 4})
	c := newCounter(store, limits)
	must(t, c.Rebuild(context.Background()))
	limits.Store(NewLimits([]Limit{{Tenant: 2, Dimension: Cards, Max: 1}}))
	if _, refused, _ := c.Admit(2, Ask{Cards: 1}); refused == nil || refused.Used != 3 || refused.Max != 1 {
		t.Fatalf("under the lowered limit = %+v", refused)
	}
	view, ready := c.View(2)
	if want := []Entry{{Limit: Limit{Tenant: 2, Dimension: Cards, Max: 1}, Used: 3, OverBy: 2}}; !ready || !reflect.DeepEqual(view, want) {
		t.Fatalf("view = %+v %v, want %+v", view, ready, want)
	}
	limits.Store(NewLimits([]Limit{{Tenant: 2, Dimension: Cards, Max: 5}}))
	if _, refused, _ := c.Admit(2, Ask{Cards: 2}); refused != nil {
		t.Fatalf("under the raised limit = %+v", refused)
	}
}

// Without a limit nothing is read: neither Run nor a stale check reads,
// and a read published under a limit is forgotten once the limits go, so a
// limit pushed later is judged on a fresh read.
func TestRunReadsNothingWithoutALimit(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{}}
	limits := &atomic.Pointer[Limits]{}
	c := newCounter(store, limits)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	for range 10 {
		store.changed.Add(1)
		c.Request()
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	if n := store.reads.Load(); n != 0 {
		t.Fatalf("reads without a limit = %d", n)
	}
	limits.Store(NewLimits([]Limit{{Tenant: 1, Dimension: Deployments, Max: 1}}))
	waitFor(t, func() bool { return c.usage.Load() != nil })
	limits.Store(nil)
	waitFor(t, func() bool { return c.usage.Load() == nil })
	cancel()
	<-done
}

// However often the rows change, Run reads at most once per floor, and a
// failed read keeps the last snapshot and is tried again.
func TestRunReadsAtMostOncePerFloor(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{2: {Cards: 1}}}
	c := New(Config{Limits: limitsOf(Limit{Tenant: 2, Dimension: Cards, Max: 4}).Load, Read: store.read, Changed: store.changed.Load, Floor: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	start := time.Now()
	for time.Since(start) < 500*time.Millisecond {
		store.changed.Add(1)
		c.Request()
		time.Sleep(time.Millisecond)
	}
	if n := store.reads.Load(); n > 12 {
		t.Fatalf("%d reads in 500ms with a floor of 50ms", n)
	}
	waitFor(t, func() bool { return c.Check(2, Ask{Cards: 4}) != nil })
	store.mu.Lock()
	store.fail = errors.New("database is locked")
	store.mu.Unlock()
	store.set(2, Usage{Cards: 0})
	before := store.reads.Load()
	waitFor(t, func() bool { return store.reads.Load() > before+1 })
	if r := c.Check(2, Ask{Cards: 4}); r == nil || r.Used != 1 {
		t.Fatalf("after failed reads = %+v, want the last snapshot's 1 used", r)
	}
	store.mu.Lock()
	store.fail = nil
	store.mu.Unlock()
	waitFor(t, func() bool { return c.Check(2, Ask{Cards: 4}) == nil })
}

// A replacement is asked what it holds beyond what it replaces: each
// dimension and model at least nothing, cards of a model the replaced
// instances do not hold in full.
func TestAnAskLessWhatItReplaces(t *testing.T) {
	a := Ask{Cards: 2, Models: []ModelCards{{Model: "H100", Cards: 1}, {Model: "A100", Cards: 1}}, MemoryBytes: 160 << 30}
	for name, c := range map[string]struct{ less, want Ask }{
		"the same":       {a, Ask{}},
		"nothing":        {Ask{}, a},
		"more":           {Ask{Cards: 4, Models: []ModelCards{{Model: "H100", Cards: 4}, {Model: "A100", Cards: 4}}, MemoryBytes: 1 << 40}, Ask{}},
		"another model":  {Ask{Cards: 2, Models: []ModelCards{{Model: "L40S", Cards: 2}}, MemoryBytes: 96 << 30}, Ask{Models: []ModelCards{{Model: "H100", Cards: 1}, {Model: "A100", Cards: 1}}, MemoryBytes: 64 << 30}},
		"one model less": {Ask{Cards: 1, Models: []ModelCards{{Model: "A100", Cards: 1}}, MemoryBytes: 80 << 30}, Ask{Cards: 1, Models: []ModelCards{{Model: "H100", Cards: 1}}, MemoryBytes: 80 << 30}},
	} {
		if got := a.Less(c.less); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// A replacement is judged on what it holds beyond what it replaces while
// its tenant is within its limits, and in full once the tenant is past
// one; either way it counts as pending in full.
func TestAReplacementIsCreditedOnlyWithinTheLimits(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{2: {Cards: 2}}}
	c := newCounter(store, limitsOf(Limit{Tenant: 2, Dimension: Cards, Max: 2}))
	must(t, c.Rebuild(context.Background()))
	one := Ask{Cards: 1}
	if _, refused, _ := c.Admit(2, one); refused == nil {
		t.Fatal("a launch at the limit was let through")
	}
	r, refused, ready := c.AdmitReplacing(2, one, one)
	if refused != nil || !ready {
		t.Fatalf("a replacement at the limit = %+v, %v", refused, ready)
	}
	if _, refused, _ := c.AdmitReplacing(2, one, one); refused == nil || refused.Used != 3 {
		t.Fatalf("a second replacement past the limit = %+v, want refused with 3 used (the first counted in full)", refused)
	}
	c.Release(r)
	store.set(2, Usage{Cards: 3}) // a lowered limit, or a replacement read and not yet traded
	must(t, c.Rebuild(context.Background()))
	if _, refused, _ := c.AdmitReplacing(2, one, one); refused == nil || refused.Asked != 1 {
		t.Fatalf("a replacement of a tenant past its limit = %+v, want judged in full", refused)
	}
}

// The guard is per limit: a GPU model's lowered limit the tenant is past
// judges the replacement's cards of that model in full, and takes nothing
// from the credit under the other limits it is within.
func TestALimitPastTakesOnlyItsOwnCredit(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{2: {Cards: 10, CardsByModel: map[string]int64{"H100": 4, "A100": 6}}}}
	c := newCounter(store, limitsOf(Limit{Tenant: 2, Dimension: Cards, Max: 10}, Limit{Tenant: 2, Dimension: Cards, GPUModel: "H100", Max: 2}))
	must(t, c.Rebuild(context.Background()))
	a100 := Ask{Cards: 1, Models: []ModelCards{{Model: "A100", Cards: 1}}}
	r, refused, _ := c.AdmitReplacing(2, a100, a100)
	if refused != nil {
		t.Fatalf("an A100 replacement at the cards limit, past only the H100 limit = %+v, want let through", refused)
	}
	c.Release(r)
	h100 := Ask{Cards: 1, Models: []ModelCards{{Model: "H100", Cards: 1}}}
	if _, refused, _ := c.AdmitReplacing(2, h100, h100); refused == nil || refused.GPUModel != "H100" || refused.Asked != 1 {
		t.Fatalf("an H100 replacement past the H100 limit = %+v, want refused by it in full", refused)
	}
}

// A snapshot is read again once it is MaxAge old even when nothing this
// process saw changed: another member's writes do not move this
// process's bus.
func TestASnapshotIsReadAgainWhenItIsOld(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{2: {Cards: 1}}}
	var now atomic.Int64
	clock := func() time.Time { return time.Unix(0, now.Load()) }
	c := New(Config{Limits: limitsOf(Limit{Tenant: 2, Dimension: Cards, Max: 4}).Load, Read: store.read, Changed: store.changed.Load,
		MaxAge: time.Minute, Now: clock})
	must(t, c.Rebuild(context.Background()))
	now.Add(int64(time.Minute - time.Nanosecond))
	if c.stale() {
		t.Fatal("stale before MaxAge with nothing changed")
	}
	now.Add(int64(time.Nanosecond))
	if !c.stale() {
		t.Fatal("not stale at MaxAge")
	}
	must(t, c.Rebuild(context.Background()))
	if c.stale() {
		t.Fatal("stale right after a read")
	}
}

// The events are hints: whichever changes the counter is told of (here a
// random part of them is lost), once the rows stop changing the snapshot
// is what a read from scratch finds.
func TestAReadIsTheTruthWhateverEventsWereLost(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{}}
	var told atomic.Uint64
	c := New(Config{Limits: limitsOf(Limit{Tenant: 1, Dimension: Cards, Max: 1000}).Load, Read: store.read, Changed: told.Load, Floor: 5 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	rng := rand.New(rand.NewPCG(1, 2))
	for range 300 {
		tenant := uint(1 + rng.IntN(5))
		store.set(tenant, Usage{Cards: rng.Int64N(50), MemoryBytes: rng.Int64N(1 << 36), Deployments: rng.Int64N(9)})
		if rng.IntN(3) > 0 {
			told.Add(1) // a third of the changes are never announced
		}
		if rng.IntN(10) == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	told.Add(1)
	want, _ := store.read(ctx)
	waitFor(t, func() bool {
		snap := c.usage.Load()
		if snap == nil || len(snap.byTenant) != len(want) {
			return false
		}
		for k, v := range want {
			if got := snap.byTenant[k]; got == nil || !reflect.DeepEqual(*got, v) {
				return false
			}
		}
		return true
	})
}

// The checks allocate nothing on the allow path: a tenant without a limit,
// an intent under its limits, and a launch let through and released once
// the counter has seen its tenant.
func TestTheHotPathDoesNotAllocate(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{2: {Cards: 1, CardsByModel: map[string]int64{"A100": 1}}}}
	c := newCounter(store, limitsOf(Limit{Tenant: 2, Dimension: Cards, Max: 64}, Limit{Tenant: 2, Dimension: Cards, GPUModel: "A100", Max: 64}))
	must(t, c.Rebuild(context.Background()))
	ask := Ask{Cards: 2, Models: []ModelCards{{"A100", 2}}, MemoryBytes: 1 << 30}
	r, _, _ := c.Admit(2, ask) // the counter meets tenant 2 and its model
	c.Release(r)
	for name, f := range map[string]func(){
		"admit without a limit": func() { c.Admit(7, ask) },
		"launch limited?":       func() { c.LaunchLimited(7); c.LaunchLimited(2) },
		"check under the limit": func() { c.Check(2, ask) },
		"admit and release": func() {
			r, refused, _ := c.Admit(2, ask)
			if refused != nil {
				panic(refused)
			}
			c.Release(r)
		},
		"admit, commit and release": func() {
			r, _, _ := c.Admit(2, ask)
			c.Commit(r)
			c.Release(r)
		},
	} {
		if n := testing.AllocsPerRun(200, f); n != 0 {
			t.Errorf("%s: %v allocations", name, n)
		}
	}
}

// A limit on deployments is judged at the write, never at a launch: a
// tenant limited only on deployments launches before the usage is read and
// holds nothing pending, while a cards, model or memory limit makes its
// launches wait for that read.
//
//	go test -tags tenantguard -run TestADeploymentsLimitNeverHoldsALaunch ./internal/server/countlimit/
func TestADeploymentsLimitNeverHoldsALaunch(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{}}
	c := newCounter(store, limitsOf(Limit{Tenant: 1, Dimension: Deployments, Max: 1},
		Limit{Tenant: 2, Dimension: Cards, GPUModel: "A100", Max: 4}, Limit{Tenant: 3, Dimension: GPUMemoryMiB, Max: 1024}))
	if !c.Limited(1) || c.LaunchLimited(1) {
		t.Fatalf("tenant 1: limited %v, launch limited %v; want limited, not at launch", c.Limited(1), c.LaunchLimited(1))
	}
	r, refused, ready := c.Admit(1, Ask{Cards: 8, MemoryBytes: 1 << 40})
	if r != (Reservation{}) || refused != nil || !ready {
		t.Fatalf("a launch of tenant 1 before any read = %+v %v %v, want let through holding nothing", r, refused, ready)
	}
	if view, _ := c.View(1); view != nil {
		t.Fatalf("view before a read = %+v", view)
	}
	for _, tenant := range []uint{2, 3} {
		if !c.LaunchLimited(tenant) {
			t.Fatalf("tenant %d is not launch limited", tenant)
		}
		if _, _, ready := c.Admit(tenant, Ask{Cards: 1}); ready {
			t.Fatalf("tenant %d launched before the usage was read", tenant)
		}
	}
	if c.LaunchLimited(9) {
		t.Fatal("a tenant without a limit is launch limited")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// The view counts the launches let through since the last read, shows
// nothing before the first read, and pages every tenant with a limit by
// tenant id.
func TestTheViewShowsWhatEachTenantHolds(t *testing.T) {
	store := &fakeStore{usage: map[uint]Usage{2: {Cards: 1, MemoryBytes: 3*mib + 1}, 9: {Deployments: 4}}}
	c := newCounter(store, limitsOf(
		Limit{Tenant: 2, Dimension: Cards, Max: 4},
		Limit{Tenant: 2, Dimension: GPUMemoryMiB, Max: 10},
		Limit{Tenant: 5, Dimension: Cards, GPUModel: "A100", Max: 2},
		Limit{Tenant: 9, Dimension: Deployments, Max: 3},
	))
	if v, ready := c.View(2); ready || v != nil {
		t.Fatalf("before the first read = %+v %v", v, ready)
	}
	if v, ready := c.View(7); !ready || v != nil {
		t.Fatalf("a tenant without a limit = %+v %v", v, ready)
	}
	must(t, c.Rebuild(context.Background()))
	if _, refused, _ := c.Admit(2, Ask{Cards: 2, MemoryBytes: mib}); refused != nil {
		t.Fatal(refused)
	}
	v, _ := c.View(2)
	want := []Entry{
		{Limit: Limit{Tenant: 2, Dimension: Cards, Max: 4}, Used: 3, Available: 1},
		{Limit: Limit{Tenant: 2, Dimension: GPUMemoryMiB, Max: 10}, Used: 5, Available: 5},
	}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("view = %+v, want %+v", v, want)
	}
	page, next, _ := c.ViewAcrossTenants(0, 2)
	if len(page) != 2 || page[0].Tenant != 2 || page[1].Tenant != 5 || next != 5 {
		t.Fatalf("first page = %+v next %d", page, next)
	}
	if e := page[1].Entries; len(e) != 1 || e[0].Used != 0 || e[0].Available != 2 {
		t.Fatalf("tenant 5 = %+v", e)
	}
	page, next, _ = c.ViewAcrossTenants(next, 2)
	if len(page) != 1 || page[0].Tenant != 9 || next != 0 || page[0].Entries[0].OverBy != 1 {
		t.Fatalf("last page = %+v next %d", page, next)
	}
	if page, next, _ := c.ViewAcrossTenants(9, 2); page != nil || next != 0 {
		t.Fatalf("past the end = %+v %d", page, next)
	}
}
