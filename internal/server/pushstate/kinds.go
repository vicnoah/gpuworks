package pushstate

import (
	"slices"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/fleetcap"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// tableKind describes one kind of pushed table: everything the framework
// of this package knows about the kind (ADR 0084 decision 5). The kind's
// descriptor and the code only it uses are in its own kind_<name>.go file;
// every other file reads kinds through descriptors alone and names none
// (the budget pushstate_kind_refs_outside_descriptors). Adding a kind is a
// descriptor, its typed rows in package pstate and the hook that enforces
// it.
//
// Strict decoding, the row limits and the class of a kind are the wire
// contract's, in pkg/extapi (extapi.DecodeTable, extapi.ClassOf); the
// descriptor states the class again and TestEveryKindHasADescriptor holds
// the two equal.
type tableKind struct {
	// name is the kind, as pushed and persisted.
	name string
	// class is how owners' tables combine and lapse (ADR 0071 decision 8).
	class extapi.Class
	// access is who may push the kind at all.
	access access
	// merge is the rule the kind's combine follows across owners.
	merge merge
	// modulesOnly is set for a kind only compiled modules push
	// (extapi.ModuleTableKinds): a plugin's push of it is refused whatever
	// permissions it holds.
	modulesOnly bool

	// owns checks every row of t names only what the pusher answers for
	// (o); nil when access alone decides.
	owns func(o *ownership, t extapi.Table) *extapi.WireError
	// count is the number of entries in t (EntriesOf).
	count func(t extapi.Table) int

	// normalize returns t in the one form the core keeps (normalize).
	normalize func(t extapi.Table) extapi.Table
	// entries maps each entry of t to the value compared to tell whether
	// it changed; a push writes only the entries that did.
	entries func(t extapi.Table) map[string]any
	// whole is set for a kind whose table is one entry, written whole on
	// every push.
	whole bool
	// rows appends t's typed rows to r, of the entries keep accepts; a
	// kind's header row always.
	rows func(owner string, t extapi.Table, keep func(entry string) bool, params paramRows, r *pstate.Rows)
	// empty is a table of the kind with no rows, which load fills.
	empty func() extapi.Table
	// load fills the tables in l from the typed rows of r.
	load func(r *pstate.Rows, l *loader)

	// compile builds the form owner's table t is combined from (part's
	// compiled); nil for a kind that is never combined.
	compile func(owner string, t extapi.Table) any
	// next is the earliest instant after now at which one of p's
	// timelines takes a step, or math.MaxInt64; nil for a kind without
	// timelines.
	next func(p *part, now int64) int64
	// grace is the down grace in seconds p sets for its owner's grants, 0
	// for the default; nil for a kind that sets none.
	grace func(p *part) int
	// combine fills the kind's fields of c from every owner's parts at
	// e.now, following merge, and names the instants it next changes at
	// through e.soon; nil for a kind that is never combined.
	combine func(s *State, c *Combined, e *combineEnv)
	// changed compares the kind's fields of c with prev's (nil at the
	// first combination) once c is published: the nodes whose hold
	// changed, and whether what the console shows changed.
	changed func(s *State, prev, c *Combined) (nodes []uint, shown bool)
	// override checks an administrator's override of one entry of p, a
	// restriction (ADR 0071 decision 10); nil for a kind with no entry an
	// override can name.
	override func(p *part, req OverrideRequest, now int64) *messages.ProductError
	// entryValue is the value of one entry of t that a new push must
	// change for an override of it to be superseded; nil with override.
	entryValue func(t extapi.Table, entry string) any
	// impact adds to im what uninstalling an owner would change of the
	// kind: with and without are every kind combined with the owner and
	// without it (UninstallImpact). Nodes may be added in any order and
	// more than once; nil for a kind whose uninstall changes nothing
	// enforced.
	impact func(s *State, with, without *Combined, im *Impact)
}

// merge is how several owners' tables of one kind combine (ADR 0071
// decision 8): a merge only ever tightens what an owner restricted, so
// installing a package never loosens another's restriction.
type merge uint8

const (
	// mergeUnion keeps every owner's entries; on an entry two owners name
	// (a node), the owner first by id keeps its own (unionFirst).
	mergeUnion merge = iota + 1
	// mergeMin takes, per limit, the tightest; on a tie the owner first
	// by id (tighter).
	mergeMin
	// mergeExclusive takes, per key, only the row of the owner that
	// answers for the key (registry.answers).
	mergeExclusive
	// mergeNone never combines the kind: it is stored and relayed.
	mergeNone
	// mergeIntersect allows, per key, only what every owner that names
	// the key allows (ADR 0084 decision 5's "全体放行"): one more owner
	// can only take away (intersect).
	mergeIntersect
)

// mergesOf are the merge rules a kind of each class may follow: a
// restriction only tightens, a grant has one answer per key, display is
// shown whole, and opaque rows are never combined.
var mergesOf = map[extapi.Class][]merge{
	extapi.Restrict:     {mergeUnion, mergeMin, mergeIntersect},
	extapi.Grant:        {mergeExclusive},
	extapi.DisplayClass: {mergeUnion},
	extapi.Opaque:       {mergeNone},
}

// unionFirst adds entry k with v to out unless an owner before already
// added it (mergeUnion over parts in owner order).
func unionFirst[K comparable, V any](out map[K]V, k K, v V) {
	if _, ok := out[k]; !ok {
		out[k] = v
	}
}

// tighter reports whether next binds tighter than cur (mergeMin): it is a
// limit, and cur is none or a higher one. An equal limit is not tighter,
// so the owner first by id keeps it.
func tighter(cur, next fleetcap.Limit) bool {
	return next.Limited && (!cur.Limited || next.Max < cur.Max)
}

// intersect is what both sorted sets a and b hold, sorted (mergeIntersect):
// never more than either.
func intersect(a, b []string) []string {
	var out []string
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case a[i] < b[j]:
			i++
		case a[i] > b[j]:
			j++
		default:
			out = append(out, a[i])
			i, j = i+1, j+1
		}
	}
	return out
}

// combineEnv is what one combination gives each kind's combine.
type combineEnv struct {
	// now is the extclock instant combined at; soon names a later instant
	// at which the combination changes on its own.
	now  int64
	soon func(at int64)
	// prev is the snapshot published before, nil at the first.
	prev *Combined
	// overrides are the overrides in force by owner and kind, then entry.
	overrides map[ownerKind]map[string]*Override
	// dirty is set when a commit, the installed packages or a load
	// changed the parts since prev: a kind whose combination does not
	// follow the clock reuses prev's otherwise.
	dirty bool
}

// access is who may push a kind at all, before its rows are checked.
type access uint8

const (
	// accessByRow lets every pusher push; owns checks each row.
	accessByRow access = iota + 1
	// accessGranted is a privileged kind: the pusher's certificate grants
	// the table (grants.tables).
	accessGranted
	// accessAuthority is the namespace authority's alone
	// (grants.authority_id).
	accessAuthority
	// accessApproved needs the administrator's approved push:<kind>.
	accessApproved
)

// allows reports whether p may push kind, and what it needs when not.
func (a access) allows(p *Pusher, kind string) (ok bool, needs string) {
	switch a {
	case accessByRow:
		return true, ""
	case accessGranted:
		return slices.Contains(p.Grants.Tables, kind), "grants.tables:" + kind
	case accessAuthority:
		return p.Grants.AuthorityID != "" && p.Grants.AuthorityID == p.ID, "grants.authority_id"
	}
	needs = "push:" + kind
	return p.hasPermission(needs), needs
}

// kindList is every kind, sorted by name; kindsByName indexes it. Both are
// filled once at init from the descriptors and never changed.
var (
	kindList    []*tableKind
	kindsByName map[string]*tableKind
)

func init() {
	kindList = []*tableKind{actionRestrictionsKind, attestationsKind, availabilityKind, bannersKind, countLimitsKind, fleetCapacityKind, nodeHoldsKind, tenantCapacityKind}
	slices.SortFunc(kindList, func(a, b *tableKind) int { return strings.Compare(a.name, b.name) })
	kindsByName = make(map[string]*tableKind, len(kindList))
	for _, k := range kindList {
		kindsByName[k.name] = k
	}
}

// kindNamed is the descriptor of kind, or nil for a kind this build does
// not define.
func kindNamed(kind string) *tableKind { return kindsByName[kind] }

// kindOf is the descriptor of t's kind, or nil.
func kindOf(t extapi.Table) *tableKind {
	if t == nil {
		return nil
	}
	return kindNamed(t.TableKind())
}

// ownership answers, for one push, whether the pusher answers for what a
// row names.
type ownership struct {
	// code refuses a notice whose code the pusher does not list.
	code func(field, row string, n *extapi.Notice) *extapi.WireError
	// key refuses a feature key the pusher does not answer for; "" names
	// none.
	key func(field, row, k string) *extapi.WireError
	// action reports whether extension (an installed package or a
	// compiled extension of this server) declares action on a route;
	// extension whether it declares any.
	action    func(extension, action string) bool
	extension func(extension string) bool
}

// loader rebuilds tables from stored rows: tables holds one empty table per
// owner record, keyed by owner and kind.
type loader struct {
	tables map[ownerKind]extapi.Table
	params map[noticeKey]extapi.Params
}

// table is owner's table of kind, or nil when owner has no record of it.
func (l *loader) table(owner, kind string) extapi.Table { return l.tables[ownerKind{owner, kind}] }

// notice is a stored optional notice; nil without a code.
func (l *loader) notice(owner, kind, entry, slot, code string) *extapi.Notice {
	if code == "" {
		return nil
	}
	return &extapi.Notice{Code: code, Params: l.params[noticeKey{owner, kind, entry, slot}]}
}

// noticeValue is a stored required notice; a missing code leaves it empty,
// which the table's validation then refuses.
func (l *loader) noticeValue(owner, kind, entry, slot, code string) extapi.Notice {
	if n := l.notice(owner, kind, entry, slot, code); n != nil {
		return *n
	}
	return extapi.Notice{}
}
