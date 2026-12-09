// Package countlimit counts what each tenant holds of the dimensions a count
// limit names and answers whether new work fits under the limits in force
// (ADR 0102). The dimensions and how each is counted are defined here and
// nowhere else; the limits come from pushed state (table count_limits), and
// the usage from the store, read off the hot path by Counter.
//
// Every answer is one atomic load of the limits, one of the usage and map
// lookups; the launch path also takes the counter's own lock to record what
// it lets through until a rebuild reads its rows. Nothing here reads the
// store on a check, and nothing is ever evicted: a limit only refuses new
// work.
package countlimit

import (
	"cmp"
	"slices"
	"strings"
)

// Dimension is what a limit counts. The set is closed: a pushed row naming
// another is refused whole, so no limit is silently ignored.
type Dimension uint8

const (
	// Cards are the cards live instances hold: one per card an instance
	// holds, a shared slice included; optionally of one GPU model.
	Cards Dimension = iota + 1
	// GPUMemoryMiB is the GPU memory live instances hold on their cards,
	// charged as the card ledger charges it, a sleeping instance as awake.
	GPUMemoryMiB
	// Deployments are the deployments not being deleted, stopped ones
	// included.
	Deployments
)

var dimensionNames = [...]string{Cards: "cards", GPUMemoryMiB: "gpu_memory_mib", Deployments: "deployments"}

// ParseDimension is the dimension named s, false for a name that is none.
func ParseDimension(s string) (Dimension, bool) {
	for d := Cards; d <= Deployments; d++ {
		if dimensionNames[d] == s {
			return d, true
		}
	}
	return 0, false
}

// String is the dimension's name on the wire.
func (d Dimension) String() string {
	if d >= Cards && d <= Deployments {
		return dimensionNames[d]
	}
	return ""
}

// TakesGPUModel reports whether a row of the dimension may narrow it to the
// cards of one GPU model.
func (d Dimension) TakesGPUModel() bool { return d == Cards }

// LevelTenant is the level of a limit set for a whole tenant, the only one
// rows have today.
const LevelTenant = "tenant"

// Notice is the code (and its parameters) the owner of a limit pushed for
// refusals under it.
type Notice struct {
	Code   string
	Params map[string]any
}

// Limit is one limit in force: the most of Dimension Tenant may hold, of the
// cards of GPUModel only when it is set.
type Limit struct {
	Tenant    uint
	Dimension Dimension
	GPUModel  string
	Max       int64
	Notice    *Notice
}

// tenantLimits are one tenant's limits, by what each binds.
type tenantLimits struct {
	// rows are the tenant's limits ordered by dimension, then GPU model.
	rows []Limit
	// cards, memory and deployments index rows, -1 for none.
	cards, memory, deployments int
	// byModel indexes the rows of a GPU model's cards.
	byModel map[string]int
}

// launches reports whether a launch counts against any of t's limits:
// cards, a GPU model's cards or GPU memory. Deployments are counted at the
// write, never at a launch.
func (t *tenantLimits) launches() bool {
	return t.cards >= 0 || t.memory >= 0 || len(t.byModel) > 0
}

// Limits are every limit in force, compiled once per change of the pushed
// rows and never modified after: what each check reads with one atomic
// load. A nil *Limits limits nothing.
type Limits struct {
	byTenant map[uint]*tenantLimits
	tenants  []uint
}

// NewLimits compiles rows, at most one per tenant, dimension and GPU model
// (the merge of every owner's rows); nil for none.
func NewLimits(rows []Limit) *Limits {
	if len(rows) == 0 {
		return nil
	}
	sorted := slices.Clone(rows)
	slices.SortFunc(sorted, compareLimits)
	l := &Limits{byTenant: map[uint]*tenantLimits{}}
	for _, r := range sorted {
		t := l.byTenant[r.Tenant]
		if t == nil {
			t = &tenantLimits{cards: -1, memory: -1, deployments: -1}
			l.byTenant[r.Tenant] = t
			l.tenants = append(l.tenants, r.Tenant)
		}
		i := len(t.rows)
		t.rows = append(t.rows, r)
		switch {
		case r.Dimension == Cards && r.GPUModel != "":
			if t.byModel == nil {
				t.byModel = map[string]int{}
			}
			t.byModel[r.GPUModel] = i
		case r.Dimension == Cards:
			t.cards = i
		case r.Dimension == GPUMemoryMiB:
			t.memory = i
		case r.Dimension == Deployments:
			t.deployments = i
		}
	}
	return l
}

func compareLimits(a, b Limit) int {
	if c := cmp.Compare(a.Tenant, b.Tenant); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Dimension, b.Dimension); c != 0 {
		return c
	}
	return strings.Compare(a.GPUModel, b.GPUModel)
}

// tenant is tenant's limits, nil when it has none.
func (l *Limits) tenant(tenant uint) *tenantLimits {
	if l == nil {
		return nil
	}
	return l.byTenant[tenant]
}

// Rows are tenant's limits ordered by dimension, then GPU model; nil when
// it has none. The slice is the snapshot's: callers do not modify it.
func (l *Limits) Rows(tenant uint) []Limit {
	if t := l.tenant(tenant); t != nil {
		return t.rows
	}
	return nil
}

// Tenants are the tenants with a limit, ascending.
func (l *Limits) Tenants() []uint {
	if l == nil {
		return nil
	}
	return l.tenants
}

// DeploymentsCap is tenant's limit on deployments, for the count the
// store makes in the transaction that inserts one.
func (l *Limits) DeploymentsCap(tenant uint) (Limit, bool) {
	t := l.tenant(tenant)
	if t == nil || t.deployments < 0 {
		return Limit{}, false
	}
	return t.rows[t.deployments], true
}
